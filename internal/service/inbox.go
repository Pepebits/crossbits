package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/webhook"
)

// ErrNotAllowed is the only answer to a message without a good signature, whether its address exists or not.
var ErrNotAllowed = errors.New("the address or the signature is not right")

// inbox is the source of what other programs send. It was saved when it arrived, so it is read from the database.
type inbox struct {
	store *store.Store
	id    int64
	site  string
}

func (i *inbox) List(ctx context.Context, since time.Time) ([]source.Item, error) {
	return i.store.ItemsSince(ctx, i.id, since)
}

func (i *inbox) Get(ctx context.Context, ref string) (source.Item, error) {
	item, err := i.store.Item(ctx, i.id, ref)
	if errors.Is(err, store.ErrNotFound) {
		err = source.ErrGone
	}
	return item, err
}

func (i *inbox) Latest(ctx context.Context) (source.Item, error) {
	item, err := i.store.LatestItem(ctx, i.id)
	if errors.Is(err, store.ErrNotFound) {
		err = source.ErrEmpty
	}
	return item, err
}

func (i *inbox) Owns(link string) bool { return source.SameSite(i.site, link) }

// Every is short because it only looks at the database.
func (i *inbox) Every() time.Duration { return 5 * time.Second }

func (i *inbox) Check(ctx context.Context) (text.Message, error) {
	item, err := i.Latest(ctx)
	if errors.Is(err, source.ErrEmpty) {
		return text.New("it is ready and nothing has arrived yet"), nil
	}
	return text.New("the last one to arrive was %q", item.Title), err
}

// HookURL is where another program sends its items. It is empty when incoming webhooks are off.
func (s *Service) HookURL(c store.Connection) string {
	if s.HooksURL == "" || c.Kind != WebhookIn {
		return ""
	}
	return strings.TrimRight(s.HooksURL, "/") + "/in/" + c.Name
}

type words []string

// UnmarshalJSON takes "a, b", ["a", "b"] or [{"name": "a"}], because every program writes a list its own way.
func (w *words) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*w = strings.Split(one, ",")
		return nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}
	for _, x := range list {
		var named struct{ Name string }
		if json.Unmarshal(x, &one) == nil {
			*w = append(*w, one)
		} else if json.Unmarshal(x, &named) == nil {
			*w = append(*w, named.Name)
		}
	}
	return nil
}

func (w words) terms() (out []source.Term) {
	for _, name := range w {
		if name = source.Plain(name); name != "" && len(out) < 20 {
			out = append(out, source.NewTerm(recipe.Shorten(name, 80)))
		}
	}
	return out
}

// message is what another program sends. Some fields have a second name, the usual one elsewhere.
type message struct {
	ID          any    `json:"id"`
	Title       string `json:"title"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Link        string `json:"link"`
	Excerpt     string `json:"excerpt"`
	Description string `json:"description"`
	Summary     string `json:"summary"`
	Image       string `json:"image"`
	Tags        words  `json:"tags"`
	Author      words  `json:"author"`
	Authors     words  `json:"authors"`
}

func first(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// Receive saves an item that another program sends to a connection. Sending it again with the same id, or the
// same link when it has none, corrects it. An error with text is for the sender.
func (s *Service) Receive(ctx context.Context, name string, h http.Header, body []byte) error {
	c, err := s.Store.Connection(ctx, name)
	if errors.Is(err, store.ErrNotFound) || err == nil && c.Kind != WebhookIn {
		return ErrNotAllowed
	}
	if err != nil {
		return err
	}
	secret, err := s.secret(ctx, c)
	if err != nil {
		return err
	}
	now := time.Now()
	if !webhook.Verify(secret, h, now, body) {
		return ErrNotAllowed
	}

	var envelope struct {
		message
		Data *message `json:"data"`
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&envelope); err != nil {
		return text.Errorf("the body is not the JSON that is expected")
	}
	m := envelope.message
	if envelope.Data != nil {
		m = *envelope.Data
	}
	item := source.Item{
		Title: recipe.Shorten(source.Plain(first(m.Title, m.Name)), 300), URL: first(m.URL, m.Link),
		Excerpt: recipe.Shorten(source.Plain(first(m.Excerpt, m.Description, m.Summary)), 1000), Tags: m.Tags.terms(),
		Authors: append(m.Author, m.Authors...).terms(), PublishedAt: now,
	}
	if item.Title == "" || item.URL == "" {
		return text.Errorf("it needs a title and a url")
	}
	if u, err := url.Parse(item.URL); err != nil || len(item.URL) > 2000 || !source.SameSite(c.Address, u.String()) {
		return text.Errorf("the url must belong to %s", c.Address)
	}
	if u, err := url.Parse(m.Image); err == nil && u.Scheme == "https" && len(m.Image) <= 2000 {
		item.Image = m.Image
	}
	switch id := m.ID.(type) {
	case string:
		item.ExternalID = strings.TrimSpace(id)
	case json.Number:
		item.ExternalID = id.String()
	}
	if item.ExternalID == "" {
		item.ExternalID = item.URL
	}
	item.ExternalID = source.ShortID(item.ExternalID)
	return s.Store.SaveItem(ctx, c.ID, item)
}
