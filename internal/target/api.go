package target

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/text"
)

// api calls a network that speaks JSON and says what each failure means for the queue.
type api struct {
	http *safehttp.Client
	name string
	// describe takes the network's own explanation out of an error.
	describe func(body []byte) string
	// again, for a network that answers 400 to everything, finds the failures that pass with time.
	again func(body []byte) (limited, transient bool)
}

// do sends a request and decodes its answer into out, unless it is nil. publishes marks the only request that may leave a post behind:
// after it, a lost answer is doubtful. Any other one can be repeated.
func (a api) do(ctx context.Context, r safehttp.Request, publishes bool, out any) error {
	lost := Retry
	if publishes {
		lost = Doubtful
	}
	if r.Header == nil {
		r.Header = map[string]string{}
	}
	if r.Body != nil && r.Header["Content-Type"] == "" {
		r.Header["Content-Type"] = "application/json"
	}
	r.Header["Accept"] = "application/json"
	r.MaxBody = 256 << 10
	res, err := a.http.Do(ctx, r)
	if err != nil {
		var he *safehttp.Error
		if errors.As(err, &he) && !he.Sent {
			lost = Retry
		}
		return &Error{Outcome: lost, Err: err}
	}
	if res.Status >= 200 && res.Status < 300 {
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(res.Body, out); err != nil {
			return &Error{Outcome: lost, Err: text.Errorf("%s accepted it but its answer was not understood", a.name)}
		}
		return nil
	}
	e := &Error{Outcome: Rejected, Status: res.Status, Err: text.Errorf("%s answered %s: %s", a.name, res.Status, clip(a.describe(res.Body), 200))}
	switch {
	case res.Status == http.StatusTooManyRequests:
		e.Outcome, e.After = Retry, retryAfter(res.Header, time.Now())
	case res.Status == http.StatusRequestTimeout || res.Status >= 500:
		e.Outcome = lost
	case a.again != nil:
		if limited, transient := a.again(res.Body); limited {
			e.Outcome = Retry
		} else if transient {
			e.Outcome = lost
		}
	}
	return e
}

// refused tells whether an error is the network answering with a status.
func (a api) refused(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

// retryAfter reads when to come back, in the header of each network.
func retryAfter(h http.Header, now time.Time) time.Duration {
	var wait time.Duration
	if s, err := strconv.ParseFloat(h.Get("Retry-After"), 64); err == nil {
		wait = time.Duration(min(s, 86400) * float64(time.Second))
	} else if s, err := strconv.ParseInt(h.Get("RateLimit-Reset"), 10, 64); err == nil {
		wait = time.Unix(s, 0).Sub(now)
	} else if t, err := time.Parse(time.RFC3339, h.Get("X-RateLimit-Reset")); err == nil {
		wait = t.Sub(now)
	}
	return min(max(wait, 0), 24*time.Hour)
}

func body(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only maps and structs of this package get here
	}
	return b
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func verbatim(s string) string { return s }

var hashtag = regexp.MustCompile(`(^|\s)(#[\p{L}\p{N}_]+)`)

// plainHTML shows a text without markup as a network does: with its links and hashtags in colour.
func plainHTML(s string) string {
	s = plainURL.ReplaceAllString(html.EscapeString(s), `<span class="link">$0</span>`)
	return hashtag.ReplaceAllString(s, `$1<span class="link">$2</span>`)
}
