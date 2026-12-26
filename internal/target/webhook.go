package target

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
	"github.com/Pepebits/crossbits/internal/webhook"
)

// Webhook sends each item to any program that takes a POST, signed.
type Webhook struct {
	api
	url string
}

func NewWebhook(client *safehttp.Client, address string) *Webhook {
	return &Webhook{api: api{http: client, name: "Webhook", describe: func([]byte) string { return "" }}, url: address}
}

func (w *Webhook) Limits() Limits { return Limits{MaxChars: 10000, PerDay: 100} }

func (w *Webhook) DefaultTemplate() recipe.Template { return "{title}\n\n{url}" }

func (w *Webhook) Render(item source.Item, tpl recipe.Template) (Post, error) {
	out, err := tpl.Render(item, w.Limits().MaxChars, verbatim)
	return Post{Text: out, Item: item}, err
}

func (w *Webhook) Preview(post Post) string { return plainHTML(post.Text) }

func (w *Webhook) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	names := func(terms []source.Term) []string {
		out := []string{}
		for _, t := range terms {
			out = append(out, t.Name)
		}
		return out
	}
	now := time.Now().UTC()
	b := body(map[string]any{"type": "item.published", "timestamp": now.Format(time.RFC3339), "data": map[string]any{
		"id": post.Item.ExternalID, "text": post.Text, "title": post.Item.Title, "url": post.Item.URL, "excerpt": post.Item.Excerpt,
		"image": post.Item.Image, "tags": names(post.Item.Tags), "authors": names(post.Item.Authors), "published_at": post.Item.PublishedAt.UTC().Format(time.RFC3339),
	}})
	// webhook-id is the same if this delivery is tried again, so the other side can tell.
	return Result{ID: post.Key}, w.do(ctx, safehttp.Request{Method: http.MethodPost, URL: w.url, Body: b, Header: webhook.Headers(cred, post.Key, now, b)}, true, nil)
}

// Check only looks whether somebody answers there. A test message could start something on the other side.
func (w *Webhook) Check(ctx context.Context, _ vault.Secret) (text.Message, error) {
	if _, err := w.http.Do(ctx, safehttp.Request{Method: http.MethodHead, URL: w.url, MaxBody: 1 << 10}); err != nil {
		return text.Message{}, err
	}
	u, _ := url.Parse(w.url)
	return text.New("%s answers. The first real test is the first delivery", u.Host), nil
}
