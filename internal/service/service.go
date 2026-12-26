// Package service is what a person can do with CrossBits. The commands and the panel both go through it, so
// they follow the same rules.
package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
	"github.com/Pepebits/crossbits/internal/webhook"
)

const (
	DefaultDelay = 10 * time.Minute
	MaxDelay     = 24 * time.Hour
)

type Service struct {
	Store       *store.Store
	HTTP        *safehttp.Client
	TelegramAPI string
	BlueskyAPI  string
	DiscordAPI  string
	ThreadsAPI  string
	FacebookAPI string
	SlackAPI    string
	TeamsAPI    string // empty but in tests: the webhook has the address
	HooksURL    string // how other programs reach the incoming webhooks. Empty when they are off
	// Vault gives the master key when an action needs it. Most do not.
	Vault func(context.Context) (*vault.Vault, error)
}

// ---------- connections ----------

// Connection gives a clear error for one that does not exist.
func (s *Service) Connection(ctx context.Context, name string) (store.Connection, error) {
	c, err := s.Store.Connection(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return c, text.Errorf("there is no connection called %q", name)
	}
	return c, err
}

// NewConnection checks everything but the credential, so nobody types it in vain. Without a name it takes one
// from the address.
func (s *Service) NewConnection(ctx context.Context, kind, name, address string) (store.Connection, error) {
	c := store.Connection{Kind: kind, Name: strings.TrimSpace(name), Address: strings.TrimSpace(address)}
	k, err := KindOf(kind)
	if err != nil {
		return c, err
	}
	if c.Name != "" {
		if err := checkName(c.Name); err != nil {
			return c, in("name", err)
		}
	}
	if k.Flag == "url" && c.Address != "" && !strings.Contains(c.Address, "://") {
		c.Address = "https://" + c.Address
	}
	address, err = k.address(c.Address)
	if err != nil {
		return c, in("address", err) // with the address as it was written
	}
	c.Address = address
	if c.Name == "" {
		c.Name, err = free(shortName(k, address), func(n string) error { _, err := s.Store.Connection(ctx, n); return err })
		return c, err
	}
	if _, err := s.Store.Connection(ctx, c.Name); !errors.Is(err, store.ErrNotFound) {
		if err == nil {
			err = in("name", store.ErrExists)
		}
		return c, err
	}
	return c, nil
}

// check tests a credential against its service and describes what it found.
func (s *Service) check(ctx context.Context, c store.Connection, secret vault.Secret) (text.Message, error) {
	if IsSource(c) {
		if c.Kind == Ghost {
			if err := source.ValidGhostKey(secret); err != nil {
				return text.Message{}, err
			}
		}
		src, err := s.Source(c, secret)
		if err != nil {
			return text.Message{}, err
		}
		return src.Check(ctx)
	}
	tgt, err := s.Target(c)
	if err != nil {
		return text.Message{}, err
	}
	return tgt.Check(ctx, secret)
}

// accept turns what a person wrote into the credential to keep, and notes in c when it expires.
func (s *Service) accept(ctx context.Context, c *store.Connection, written vault.Secret) (secret vault.Secret, err error) {
	if IsSource(*c) {
		return written, nil
	}
	tgt, err := s.Target(*c)
	if err != nil {
		return written, err
	}
	if x, ok := tgt.(target.Accepter); ok {
		written, c.ExpiresAt, err = x.Accept(ctx, written)
	}
	return written, err
}

// NewSecret makes the credential of a kind that has it generated.
func NewSecret() vault.Secret { return webhook.NewSecret() }

func (s *Service) AddConnection(ctx context.Context, c store.Connection, secret vault.Secret) (text.Message, error) {
	v, err := s.Vault(ctx)
	if err != nil {
		return text.Message{}, err
	}
	secret, err = s.accept(ctx, &c, secret)
	if err != nil {
		return text.Message{}, text.Errorf("nothing was saved: %s", err)
	}
	found, err := s.check(ctx, c, secret)
	// Somebody wrote the address of the page, or an old one of the feed.
	var other *source.OtherAddress
	if errors.As(err, &other) && other.Same {
		c.Address = other.URL
		found, err = s.check(ctx, c, secret)
	}
	if err != nil {
		return found, text.Errorf("nothing was saved: %s", err)
	}
	return found, s.Store.AddConnection(ctx, v, c, secret)
}

func (s *Service) CheckConnection(ctx context.Context, c store.Connection) (text.Message, error) {
	secret, err := s.secret(ctx, c)
	if err != nil {
		return text.Message{}, err
	}
	return s.check(ctx, c, secret)
}

func (s *Service) ReplaceSecret(ctx context.Context, c store.Connection, secret vault.Secret) (text.Message, error) {
	v, err := s.Vault(ctx)
	if err != nil {
		return text.Message{}, err
	}
	secret, err = s.accept(ctx, &c, secret)
	if err != nil {
		return text.Message{}, text.Errorf("nothing was changed: %s", err)
	}
	found, err := s.check(ctx, c, secret)
	if err != nil {
		return found, text.Errorf("nothing was changed: %s", err)
	}
	return found, s.Store.SetSecret(ctx, v, c, secret)
}

func (s *Service) secret(ctx context.Context, c store.Connection) (vault.Secret, error) {
	v, err := s.Vault(ctx)
	if err != nil {
		return vault.Secret{}, err
	}
	return c.Secret(v)
}

// Hint returns the last characters of a stored credential, or nothing when its kind has none.
func (s *Service) Hint(ctx context.Context, c store.Connection) string {
	if k, err := KindOf(c.Kind); err == nil && k.Secret == "" && !k.Generated {
		return ""
	}
	secret, err := s.secret(ctx, c)
	if err != nil {
		return "?"
	}
	return secret.Hint()
}

// ---------- recipes ----------

// RecipeForm is a recipe as a person writes it.
type RecipeForm struct {
	Name        string
	From        string
	To          []string
	Templates   map[string]string // by target. An empty one takes the default of its network
	Delay       time.Duration
	Tags        string
	ExcludeTags string
	Authors     string
	DryRun      bool
}

func FormOf(r store.Recipe) RecipeForm {
	f := RecipeForm{Name: r.Name, From: r.SourceName, Templates: map[string]string{}, Delay: r.Delay, DryRun: r.DryRun,
		Tags: strings.Join(r.Filter.Tags, ", "), ExcludeTags: strings.Join(r.Filter.ExcludeTags, ", "), Authors: strings.Join(r.Filter.Authors, ", ")}
	for _, t := range r.Targets {
		f.To = append(f.To, t.Name)
		f.Templates[t.Name] = string(t.Template)
	}
	return f
}

// sample stands for any item when a template is checked before there is one.
var sample = source.Item{Title: "Title", URL: "https://example.com/post/", Excerpt: "Excerpt",
	Authors: []source.Term{{Slug: "author", Name: "Author"}}, Tags: []source.Term{{Slug: "tag", Name: "Tag"}}}

// Recipe checks a form and turns it into a recipe.
func (s *Service) Recipe(ctx context.Context, f RecipeForm) (store.Recipe, error) {
	r := store.Recipe{Name: strings.TrimSpace(f.Name), Delay: f.Delay, DryRun: f.DryRun, Since: time.Now(),
		Filter: recipe.Filter{Tags: slugs(f.Tags), ExcludeTags: slugs(f.ExcludeTags), Authors: slugs(f.Authors)}}
	if err := checkName(r.Name); err != nil {
		return r, in("name", err)
	}
	if r.Delay < 0 || r.Delay > MaxDelay {
		return r, in("delay", text.Errorf("the margin must be between 0 and 24 hours"))
	}
	if f.From == "" || len(f.To) == 0 {
		return r, in("to", text.Errorf("a recipe needs a source and at least one target"))
	}
	from, err := s.Connection(ctx, f.From)
	if err != nil {
		return r, err
	}
	if !IsSource(from) {
		return r, text.Errorf("%s is not a source", from.Name)
	}
	r.SourceID, r.SourceName = from.ID, from.Name
	for _, name := range slices.Compact(slices.Sorted(slices.Values(f.To))) {
		c, err := s.Connection(ctx, name)
		if err != nil {
			return r, err
		}
		tgt, err := s.Target(c)
		if err != nil {
			return r, err
		}
		tpl := tgt.DefaultTemplate()
		if written := strings.TrimSpace(strings.ReplaceAll(f.Templates[name], "\r\n", "\n")); written != "" {
			tpl = recipe.Template(written)
		}
		if err := tpl.Validate(); err != nil {
			return r, in("template:"+name, text.Errorf("%s: %s", name, err))
		}
		if _, err := tgt.Render(sample, tpl); err != nil {
			return r, in("template:"+name, text.Errorf("%s: %s", name, err))
		}
		r.Targets = append(r.Targets, store.RecipeTarget{ID: c.ID, Name: c.Name, Template: tpl})
	}
	return r, nil
}

func (s *Service) CreateRecipe(ctx context.Context, f RecipeForm) (store.Recipe, error) {
	r, err := s.Recipe(ctx, f)
	if err != nil {
		return r, err
	}
	return r, s.Store.AddRecipe(ctx, r)
}

func (s *Service) UpdateRecipe(ctx context.Context, id int64, f RecipeForm) error {
	r, err := s.Recipe(ctx, f)
	if err != nil {
		return err
	}
	r.ID = id
	return s.Store.UpdateRecipe(ctx, r, time.Now())
}

type Pending int

const (
	AskPending Pending = iota
	SendPending
	DiscardPending
)

// ResumeRecipe needs to know what to do with the deliveries that waited during the pause.
func (s *Service) ResumeRecipe(ctx context.Context, r store.Recipe, p Pending) error {
	n, err := s.Store.CountPending(ctx, r.ID)
	if err != nil {
		return err
	}
	if n > 0 && p == AskPending {
		return text.Errorf("%s deliveries wait: choose whether to publish them or to discard them", n)
	}
	if p == DiscardPending {
		if _, err := s.Store.CancelPending(ctx, r.ID, text.New("discarded when the recipe was resumed")); err != nil {
			return err
		}
	}
	return s.Store.Resume(ctx, r.ID, time.Now())
}

// SourceOf opens the source of a recipe.
func (s *Service) SourceOf(ctx context.Context, r store.Recipe) (source.Source, error) {
	c, err := s.Store.ConnectionByID(ctx, r.SourceID)
	if err != nil {
		return nil, err
	}
	secret, err := s.secret(ctx, c)
	if err != nil {
		return nil, err
	}
	return s.Source(c, secret)
}

// Preview is an item as one target would get it.
type Preview struct {
	Target  string
	Kind    string
	Address string
	Text    string
	HTML    string // safe to show
	Length  int
	Max     int
}

func (s *Service) Preview(ctx context.Context, r store.Recipe, item source.Item) ([]Preview, error) {
	var out []Preview
	for _, t := range r.Targets {
		c, err := s.Store.ConnectionByID(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		tgt, err := s.Target(c)
		if err != nil {
			return nil, err
		}
		post, err := tgt.Render(item, t.Template)
		if err != nil {
			return nil, text.Errorf("%s: %s", t.Name, err)
		}
		out = append(out, Preview{Target: t.Name, Kind: c.Kind, Address: c.Address, Text: post.Text, HTML: tgt.Preview(post),
			Length: recipe.Length(post.Text), Max: tgt.Limits().MaxChars})
	}
	return out, nil
}

// Deliver queues an item that already existed. It returns only the deliveries it made: a target that
// already has one for the item does not get another.
func (s *Service) Deliver(ctx context.Context, r store.Recipe, item source.Item, now bool) ([]store.Delivery, error) {
	at := time.Now()
	due := at
	if !now {
		due = due.Add(r.Delay)
	}
	return s.Store.Enqueue(ctx, r, item, true, at, due)
}

// ---------- deliveries ----------

func (s *Service) wrongState(ctx context.Context, id int64, rule text.Message) error {
	d, err := s.Store.Delivery(ctx, id)
	if err != nil {
		return err
	}
	return text.Errorf("delivery %s is %s: %s", id, text.New(string(d.State)), rule)
}

func (s *Service) Cancel(ctx context.Context, id int64) error {
	ok, err := s.Store.Finish(ctx, id, store.Pending, store.Cancelled, text.New("by hand"))
	if err == nil && !ok {
		return s.wrongState(ctx, id, text.New("only a pending delivery can be cancelled"))
	}
	return err
}

// Retry publishes again what ended without being published. For a doubtful one, a person has to say that
// it is not there.
func (s *Service) Retry(ctx context.Context, d store.Delivery, notPublished bool) error {
	switch d.State {
	case store.Failed, store.Cancelled, store.Expired, store.DryRun:
	case store.Doubtful:
		if !notPublished {
			return text.Errorf("it may already be on %s: look there first and say that it is not", d.TargetName)
		}
	default:
		return s.wrongState(ctx, d.ID, text.New("there is nothing to retry"))
	}
	if d.RecipeID == 0 {
		return text.Errorf("its recipe was removed")
	}
	ok, err := s.Store.Requeue(ctx, d, time.Now())
	if err == nil && !ok {
		return s.wrongState(ctx, d.ID, text.New("it changed a moment ago"))
	}
	return err
}

func (s *Service) MarkSent(ctx context.Context, id int64) error {
	ok, err := s.Store.SettleSent(ctx, id, time.Now())
	if err == nil && !ok {
		return s.wrongState(ctx, id, text.New("only a doubtful delivery needs this"))
	}
	return err
}

// Dismiss forgets a delivery that failed.
func (s *Service) Dismiss(ctx context.Context, id int64) error {
	ok, err := s.Store.Finish(ctx, id, store.Failed, store.Cancelled, text.New("dismissed"))
	if err == nil && !ok {
		return s.wrongState(ctx, id, text.New("only a failed delivery can be dismissed"))
	}
	return err
}
