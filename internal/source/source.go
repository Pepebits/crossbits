// Package source reads what is new from a blog or a feed.
package source

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/text"
)

var (
	// ErrGone means the source answered and the item is not published any more.
	ErrGone = text.Errorf("it is not published any more")
	// ErrAuth means the source refused the credential, so asking again soon is useless.
	ErrAuth = text.Errorf("the credential was refused")
	// ErrEmpty means there is nothing yet.
	ErrEmpty = text.Errorf("there is nothing published yet")
)

// NotListed means a feed does not show an item. A feed only has its latest entries: an item older than all of
// them just left, and any other one was removed.
type NotListed struct{ Oldest time.Time }

func (e *NotListed) Error() string         { return e.Message().String() }
func (e *NotListed) Message() text.Message { return text.New("the feed does not show it") }

// OtherAddress means the feed is somewhere else: it moved, or what was written is the page that announces it.
type OtherAddress struct {
	URL  string
	Same bool // on the same site, so it can be used without asking
	error
}

func (e *OtherAddress) Unwrap() error { return e.error }

type Term struct {
	Slug string
	Name string
}

// Item is one published thing.
type Item struct {
	ExternalID  string
	Title       string
	URL         string
	Excerpt     string
	Image       string
	Tags        []Term
	Authors     []Term
	PublishedAt time.Time
}

type Source interface {
	// List returns what was published after since, oldest first.
	List(ctx context.Context, since time.Time) ([]Item, error)
	// Get reads one item again, by its id or its slug.
	Get(ctx context.Context, ref string) (Item, error)
	Latest(ctx context.Context) (Item, error)
	// Owns tells whether a link belongs to the site of the source. Any other one is not published.
	Owns(link string) bool
	// Every is how often it is asked.
	Every() time.Duration
	// Check tests the address and the credential and describes what it found.
	Check(ctx context.Context) (text.Message, error)
}

// SameSite reports whether a link belongs to the source's own domain.
func SameSite(base, link string) bool {
	b, err1 := url.Parse(base)
	l, err2 := url.Parse(link)
	return err1 == nil && err2 == nil && l.Host != "" && l.User == nil &&
		l.Scheme == b.Scheme && strings.EqualFold(l.Host, b.Host)
}
