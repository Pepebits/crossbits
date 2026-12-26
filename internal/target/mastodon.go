package target

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

var mastodonToken = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{16,512}$`)

// Mastodon posts in one account of any server.
type Mastodon struct {
	api
	base string
}

func NewMastodon(client *safehttp.Client, base string) *Mastodon {
	return &Mastodon{api: api{http: client, name: "Mastodon", describe: mastodonError}, base: base}
}

func mastodonError(b []byte) string {
	var e struct{ Error string }
	json.Unmarshal(b, &e)
	return e.Error
}

// MastodonAddress returns the address of a server. It also understands mastodon.social alone.
func MastodonAddress(server string) (string, error) {
	if !strings.Contains(server, "://") {
		server = "https://" + server
	}
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return "", text.Errorf("the server must look like https://mastodon.social")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

func (m *Mastodon) Limits() Limits { return Limits{MaxChars: 500, PerDay: 20} }

func (m *Mastodon) DefaultTemplate() recipe.Template { return "{title}\n\n{url}" }

func (m *Mastodon) Render(item source.Item, tpl recipe.Template) (Post, error) {
	out, err := tpl.Render(item, m.Limits().MaxChars, func(s string) string {
		if s == item.URL {
			return s
		}
		// A name such as @somebody in a title would call that person. An invisible space avoids it.
		return strings.ReplaceAll(s, "@", "@\u200b")
	})
	return Post{Text: out, Item: item}, err
}

func (m *Mastodon) Preview(post Post) string { return plainHTML(post.Text) }

func (m *Mastodon) call(ctx context.Context, token vault.Secret, method, path string, header map[string]string, payload any, publishes bool, out any) error {
	if !mastodonToken.MatchString(token.Reveal()) {
		return &Error{Outcome: Rejected, Err: text.Errorf("that does not look like an access token of Mastodon")}
	}
	r := safehttp.Request{Method: method, URL: m.base + path, Header: map[string]string{"Authorization": "Bearer " + token.Reveal()}}
	for k, v := range header {
		r.Header[k] = v
	}
	if payload != nil {
		r.Body = body(payload)
	}
	return m.do(ctx, r, publishes, out)
}

func (m *Mastodon) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	var made struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	// For an hour, the server answers the same key with the same post instead of a new one.
	err := m.call(ctx, cred, http.MethodPost, "/api/v1/statuses", map[string]string{"Idempotency-Key": post.Key},
		map[string]any{"status": post.Text, "visibility": "public"}, true, &made)
	if err != nil {
		return Result{}, err
	}
	if !source.SameSite(m.base, made.URL) {
		made.URL = ""
	}
	return Result{ID: made.ID, URL: made.URL}, nil
}

func (m *Mastodon) Check(ctx context.Context, cred vault.Secret) (text.Message, error) {
	var me struct {
		Name string `json:"acct"`
	}
	err := m.call(ctx, cred, http.MethodGet, "/api/v1/accounts/verify_credentials", nil, nil, false, &me)
	if m.refused(err, http.StatusForbidden) {
		return text.Message{}, text.Errorf("the token needs the permission %s", "profile")
	}
	if err != nil {
		return text.Message{}, err
	}
	// An empty post is never published: the server looks at the permission first and then refuses the text.
	err = m.call(ctx, cred, http.MethodPost, "/api/v1/statuses", nil, map[string]any{"status": "", "visibility": "direct"}, false, &struct{}{})
	switch {
	case m.refused(err, http.StatusForbidden):
		return text.Message{}, text.Errorf("the token needs the permission %s", "write:statuses")
	case err != nil && !m.refused(err, http.StatusUnprocessableEntity):
		return text.Message{}, err
	}
	return text.New("@%s can post on %s", me.Name, strings.TrimPrefix(m.base, "https://")), nil
}
