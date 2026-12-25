package safehttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/text"
)

func TestIsPublic(t *testing.T) {
	for _, a := range []string{
		"127.0.0.1", "10.0.0.1", "172.17.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0",
		"192.0.0.1", "198.18.0.1", "224.0.0.1", "240.0.0.1", "255.255.255.255", "::", "::1", "::ffff:127.0.0.1",
		"::ffff:10.0.0.1", "::7f00:1", "fe80::1", "fc00::1", "fd12::1", "ff02::1", "64:ff9b::7f00:1", "2002:7f00:1::",
		"2001:db8::1", "2001::1", "fe80::1%eth0",
	} {
		if IsPublic(netip.MustParseAddr(a)) {
			t.Errorf("%s counts as public", a)
		}
	}
	for _, a := range []string{"1.1.1.1", "149.154.167.220", "172.15.0.1", "2606:4700::1111", "2001:67c:4e8:f004::9"} {
		if !IsPublic(netip.MustParseAddr(a)) {
			t.Errorf("%s counts as private", a)
		}
	}
}

func do(c *Client, url string) (*Response, error) {
	return c.Do(context.Background(), Request{Method: http.MethodGet, URL: url, MaxBody: 100})
}

func TestPrivateAddressesAreBlocked(t *testing.T) {
	hit := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	c := New(Options{})
	for _, host := range []string{"127.0.0.1", "localhost", "[::1]", "[::ffff:127.0.0.1]"} {
		_, err := do(c, "https://"+host+port+"/secret-path")
		var e *Error
		if !errors.As(err, &e) || e.Sent {
			t.Errorf("%s: %v", host, err)
		}
		if host == "127.0.0.1" && !errors.Is(err, ErrPrivateAddress) {
			t.Errorf("%s was not blocked for being private: %v", host, err)
		}
	}
	if _, err := do(c, "http://example.com/"); err == nil {
		t.Error("plain http was allowed")
	}
	if hit {
		t.Error("the private server got a request")
	}
}

func TestResponses(t *testing.T) {
	followed := false
	mux := http.NewServeMux()
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/other", http.StatusFound) })
	mux.HandleFunc("/other", func(http.ResponseWriter, *http.Request) { followed = true })
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) { w.Write(make([]byte, 101)) })
	mux.HandleFunc("/cut", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := New(Options{AllowLocal: true, Timeout: 300 * time.Millisecond})

	res, err := do(c, srv.URL+"/redirect")
	if err != nil || res.Status != http.StatusFound || followed {
		t.Errorf("a redirect was followed: %v %v", res, err)
	}
	if _, err := do(c, srv.URL+"/big"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a large response was accepted: %v", err)
	}
	for _, path := range []string{"/cut", "/slow"} {
		_, err := do(c, srv.URL+path+"?key=very-secret")
		var e *Error
		if !errors.As(err, &e) || !e.Sent {
			t.Errorf("%s must count as sent: %v", path, err)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("the error shows the URL: %v", err)
		}
	}
	srv.Close()
	_, err = do(c, srv.URL+"/bot-secret")
	var e *Error
	if !errors.As(err, &e) || e.Sent || strings.Contains(err.Error(), "secret") {
		t.Errorf("a refused connection must count as not sent, without the URL: %v", err)
	}
	if _, err := do(c, "https://bad host/secret"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("invalid URL: %v", err)
	}
}

func TestErrorsForAPerson(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/cut", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := New(Options{AllowLocal: true, Timeout: 200 * time.Millisecond})
	for url, want := range map[string]string{
		srv.URL + "/cut": "127.0.0.1: se cortó la conexión", srv.URL + "/slow": "127.0.0.1: no respondió a tiempo",
		"http://127.0.0.1:1/": "127.0.0.1: no se ha podido conectar", "http:///x": "request: dirección no válida",
	} {
		_, err := do(c, url)
		if got := text.ErrorIn(text.Spanish, err); got != want {
			t.Errorf("%s: %q", url, got)
		}
	}
}
