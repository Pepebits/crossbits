// Package safehttp is the only way out to the network. It refuses private addresses, plain HTTP and
// redirects, limits the size of a response, and keeps URLs out of its errors because some carry a credential.
package safehttp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Pepebits/crossbits/internal/text"
)

var (
	ErrPrivateAddress = text.Errorf("the address is private or reserved")
	ErrTooLarge       = text.Errorf("the response is too large")
)

type Options struct {
	Timeout   time.Duration
	UserAgent string
	// AllowLocal accepts plain HTTP and private addresses. Only tests set it, to reach their fake servers.
	AllowLocal bool
}

type Client struct {
	http       *http.Client
	userAgent  string
	allowLocal bool
}

type Request struct {
	Method  string
	URL     string
	Header  map[string]string
	Body    []byte
	MaxBody int64
}

type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Error is a request without a usable response. Sent is false only when nothing left for the server, so the
// request can be repeated without any risk of doing it twice.
type Error struct {
	Host string
	Sent bool
	Err  error
}

func (e *Error) Error() string { return e.Host + ": " + e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// Message is the error for a person: the usual failures of a network in plain words.
func (e *Error) Message() text.Message {
	var timeout interface{ Timeout() bool }
	var known *text.Error
	var dial *net.OpError
	switch {
	case errors.As(e.Err, &known):
		return text.New("%s: %s", e.Host, known)
	case errors.As(e.Err, &timeout) && timeout.Timeout():
		return text.New("%s: %s", e.Host, text.New("it did not answer in time"))
	case e.Sent:
		return text.New("%s: %s", e.Host, text.New("the connection was cut"))
	case errors.As(e.Err, &dial):
		return text.New("%s: %s", e.Host, text.New("it could not be reached"))
	}
	return text.Plain(e.Error())
}

func New(o Options) *Client {
	if o.Timeout == 0 {
		o.Timeout = 15 * time.Second
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	if !o.AllowLocal {
		// Control sees the address after the DNS lookup, right before connecting, so a name that changes
		// its address between a check and the connection gains nothing.
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !IsPublic(ap.Addr()) {
				return ErrPrivateAddress
			}
			return nil
		}
	}
	return &Client{
		userAgent:  o.UserAgent,
		allowLocal: o.AllowLocal,
		http: &http.Client{
			Timeout: o.Timeout,
			// No proxy from the environment and no idle connections: there is a request every few minutes.
			Transport: &http.Transport{
				DialContext:            dialer.DialContext,
				TLSHandshakeTimeout:    10 * time.Second,
				DisableKeepAlives:      true,
				MaxResponseHeaderBytes: 64 << 10,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	u, err := url.Parse(r.URL)
	if err != nil || u.Host == "" {
		return nil, &Error{Host: "request", Err: text.Errorf("invalid URL")}
	}
	if u.Scheme != "https" && !(c.allowLocal && u.Scheme == "http") {
		return nil, &Error{Host: u.Hostname(), Err: text.Errorf("only https is allowed")}
	}

	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		// Called once the connection is ready, TLS included. Before this, the server has seen no request.
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	fail := func(err error) error {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drops the URL
		}
		return &Error{Host: u.Hostname(), Sent: connected.Load(), Err: err}
	}

	req, err := http.NewRequestWithContext(ctx, r.Method, u.String(), bytes.NewReader(r.Body))
	if err != nil {
		return nil, &Error{Host: u.Hostname(), Err: text.Errorf("invalid request")}
	}
	req.Header.Set("User-Agent", c.userAgent)
	for k, v := range r.Header {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fail(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, r.MaxBody+1))
	if err != nil {
		return nil, fail(err)
	}
	if int64(len(body)) > r.MaxBody {
		return nil, fail(ErrTooLarge)
	}
	return &Response{Status: res.StatusCode, Header: res.Header, Body: body}, nil
}

// Ranges that net/netip has no method for, from the IANA special-purpose registries. The IPv6 ones that
// embed an IPv4 address are refused whole.
var reserved = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96", "::ffff:0:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32",
		"2002::/16", "3fff::/20", "5f00::/16", "fec0::/10",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// IsPublic reports whether an address is an ordinary one on the internet.
func IsPublic(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(a) {
			return false
		}
	}
	return true
}
