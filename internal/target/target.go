// Package target publishes on each network. Adding one is a file that implements Target.
package target

import (
	"context"
	"time"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

type Limits struct {
	MaxChars int
	PerDay   int
}

type Post struct {
	Text string
	Item source.Item // for the card of its link. Without one, the text goes alone
	// Key is the same every time a delivery is tried. A network that understands it does not publish twice.
	Key string
}

type Result struct {
	ID  string
	URL string
}

type Target interface {
	Limits() Limits
	DefaultTemplate() recipe.Template
	// Render also checks the markup, so a mistake is found before the network sees it.
	Render(item source.Item, tpl recipe.Template) (Post, error)
	// Preview returns safe HTML that looks like the published text.
	Preview(post Post) string
	Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error)
	// Check tests the credential and the permissions without publishing anything.
	Check(ctx context.Context, cred vault.Secret) (text.Message, error)
}

// Accepter is a Target that does not keep what a person writes as it is.
type Accepter interface {
	// Accept takes what a person wrote and returns what has to be kept and until when it works. Zero is always.
	Accept(ctx context.Context, written vault.Secret) (vault.Secret, time.Time, error)
}

// Renewer is a Target whose credential stops working on a date and can be changed for another before.
type Renewer interface {
	// Renew returns the credential that replaces a working one.
	Renew(ctx context.Context, cred vault.Secret) (vault.Secret, time.Time, error)
}

// Outcome is what a failed Publish means for the queue.
type Outcome int

const (
	// Doubtful: the network may have published it. It is never repeated without a person's word. It is the
	// zero value, so an error nobody classified is not repeated either.
	Doubtful Outcome = iota
	// Retry: it was not published and trying again later may work.
	Retry
	// Rejected: it was not published and trying again would give the same answer.
	Rejected
)

type Error struct {
	Outcome Outcome
	Status  int           // the HTTP answer, if there was one
	After   time.Duration // for Retry, the least time to wait when the network says it
	Err     error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

func (e *Error) Message() text.Message { return text.Of(e.Err) }
