package target

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const (
	FacebookAPI = "https://graph.facebook.com"

	facebookVersion = "/v27.0" // Meta keeps each one about two years
	facebookNeeds   = "pages_manage_posts"
)

var (
	facebookPage   = regexp.MustCompile(`^[A-Za-z0-9.-]{3,80}$`)
	facebookToken  = regexp.MustCompile(`^[A-Za-z0-9]{30,1000}$`)
	facebookSecret = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// Facebook posts in one page, with a token of an app of the same person.
type Facebook struct {
	api
	base string
	page string // its id or its username
}

func NewFacebook(client *safehttp.Client, base, address string) *Facebook {
	return &Facebook{api: api{http: client, name: "Facebook", describe: metaError, again: metaAgain}, base: base, page: address}
}

// FacebookAddress returns the username of a page, or its id. It also takes the address of the page.
func FacebookAddress(page string) (string, error) {
	if u, err := url.Parse(page); err == nil && strings.Contains(page, "/") {
		if u.Host == "" { // facebook.com/name
			u, err = url.Parse("https://" + page)
		}
		if err == nil && (u.Hostname() == "facebook.com" || strings.HasSuffix(u.Hostname(), ".facebook.com")) {
			if page = strings.Trim(u.Path, "/"); page == "profile.php" {
				page = u.Query().Get("id")
			}
		}
	}
	page = strings.TrimPrefix(page, "@")
	if !facebookPage.MatchString(page) {
		return "", text.Errorf("the page must look like https://www.facebook.com/name")
	}
	return page, nil
}

func (f *Facebook) Limits() Limits { return Limits{MaxChars: 5000, PerDay: 20} }

func (f *Facebook) DefaultTemplate() recipe.Template { return "{title}\n\n{url}" }

func (f *Facebook) Render(item source.Item, tpl recipe.Template) (Post, error) {
	out, err := tpl.Render(item, f.Limits().MaxChars, verbatim)
	return Post{Text: out, Item: item}, err
}

func (f *Facebook) Preview(post Post) string { return plainHTML(post.Text) }

func (f *Facebook) get(ctx context.Context, token, path string, query url.Values, out any) error {
	r := safehttp.Request{Method: http.MethodGet, URL: f.base + facebookVersion + path + "?" + query.Encode()}
	if token != "" {
		r.Header = map[string]string{"Authorization": "Bearer " + token}
	}
	return f.do(ctx, r, false, out)
}

type facebookAccount struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	User  string   `json:"username"`
	Token string   `json:"access_token"`
	Tasks []string `json:"tasks"`
}

// is tells whether it is the page that a person wrote. Facebook does not look at the dots of a username.
func (a facebookAccount) is(page string) bool {
	plain := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, ".", "")) }
	return a.ID != "" && (a.ID == page || a.User != "" && plain(a.User) == plain(page))
}

func (f *Facebook) valid(token string) error {
	if !facebookToken.MatchString(token) {
		return &Error{Outcome: Rejected, Err: text.Errorf("that does not look like an access token of Facebook")}
	}
	return nil
}

// me is the page that a token belongs to.
func (f *Facebook) me(ctx context.Context, token string) (a facebookAccount, err error) {
	if err := f.valid(token); err != nil {
		return a, err
	}
	err = f.get(ctx, token, "/me", url.Values{"fields": {"id,name,username"}}, &a)
	if err == nil && !a.is(f.page) {
		err = &Error{Outcome: Rejected, Err: text.Errorf("the token is of %s, not of %s", a.Name, f.page)}
	}
	return a, err
}

func (f *Facebook) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	token := cred.Reveal()
	page, err := f.me(ctx, token)
	if err != nil {
		return Result{}, err
	}
	message := map[string]any{"message": post.Text}
	if post.Item.URL != "" {
		message["link"] = post.Item.URL
	}
	var made struct {
		ID string `json:"id"`
	}
	err = f.do(ctx, safehttp.Request{Method: http.MethodPost, URL: f.base + facebookVersion + "/" + url.PathEscape(page.ID) + "/feed",
		Header: map[string]string{"Authorization": "Bearer " + token}, Body: body(message)}, true, &made)
	if err != nil || made.ID == "" {
		return Result{}, err
	}
	return Result{ID: made.ID, URL: "https://www.facebook.com/" + url.PathEscape(made.ID)}, nil
}

type facebookGrant struct {
	App     string   `json:"app_id"`
	Type    string   `json:"type"`
	Valid   bool     `json:"is_valid"`
	Expires int64    `json:"expires_at"` // zero is never
	Scopes  []string `json:"scopes"`
}

func (g facebookGrant) until() time.Time {
	if g.Expires == 0 {
		return time.Time{}
	}
	return time.Unix(g.Expires, 0)
}

func (g facebookGrant) short() bool { return g.Expires != 0 && time.Until(g.until()) < 24*time.Hour }

func (f *Facebook) grant(ctx context.Context, token string) (g facebookGrant, err error) {
	var answer struct{ Data facebookGrant }
	err = f.get(ctx, token, "/debug_token", url.Values{"input_token": {token}}, &answer)
	if err == nil && !answer.Data.Valid {
		err = &Error{Outcome: Rejected, Err: text.Errorf("Facebook says that the token is not valid any more")}
	}
	return answer.Data, err
}

func (f *Facebook) Check(ctx context.Context, cred vault.Secret) (text.Message, error) {
	page, err := f.me(ctx, cred.Reveal())
	if err != nil {
		return text.Message{}, err
	}
	g, err := f.grant(ctx, cred.Reveal())
	if err != nil {
		return text.Message{}, err
	}
	if !slices.Contains(g.Scopes, facebookNeeds) {
		return text.Message{}, text.Errorf("the token needs the permission %s", facebookNeeds)
	}
	return text.New("it can post on the page %q. While its app is in development, only you see the posts", page.Name), nil
}

// Accept takes the token of a page, or the one of a person, alone or followed by the secret of the app. From the
// one of a person it gets the one of the page, which is the only thing that is kept. That one only lasts when it
// comes from a long one, and the secret is what changes a short one for a long one.
func (f *Facebook) Accept(ctx context.Context, written vault.Secret) (vault.Secret, time.Time, error) {
	fail := func(err error) (vault.Secret, time.Time, error) { return vault.Secret{}, time.Time{}, err }
	parts := strings.Fields(written.Reveal())
	if len(parts) == 0 || len(parts) > 2 {
		return fail(f.valid(""))
	}
	token := parts[0]
	if err := f.valid(token); err != nil {
		return fail(err)
	}
	if len(parts) == 2 && !facebookSecret.MatchString(parts[1]) {
		return fail(text.Errorf("that does not look like the secret of a Facebook app"))
	}
	g, err := f.grant(ctx, token)
	if err != nil {
		return fail(err)
	}
	if g.Type == "PAGE" {
		if g.short() {
			return fail(text.Errorf("that token of the page only lasts some hours. Use the one of your user and the secret of the app"))
		}
		return vault.NewSecret(token), g.until(), nil
	}
	if g.short() {
		if len(parts) == 1 {
			return fail(text.Errorf("that token only lasts some hours. Write the secret of the app too and CrossBits changes it for one that lasts"))
		}
		var made struct {
			Token string `json:"access_token"`
		}
		if err := f.get(ctx, "", "/oauth/access_token", url.Values{"grant_type": {"fb_exchange_token"}, "client_id": {g.App},
			"client_secret": {parts[1]}, "fb_exchange_token": {token}}, &made); err != nil {
			return fail(err)
		}
		token = made.Token
		if err := f.valid(token); err != nil {
			return fail(err)
		}
	}
	if token, err = f.pageToken(ctx, token); err != nil {
		return fail(err)
	}
	if g, err = f.grant(ctx, token); err != nil {
		return fail(err)
	}
	return vault.NewSecret(token), g.until(), nil
}

// pageToken looks for the page among the ones that a person manages.
func (f *Facebook) pageToken(ctx context.Context, token string) (string, error) {
	var pages struct{ Data []facebookAccount }
	if err := f.get(ctx, token, "/me/accounts", url.Values{"fields": {"id,name,username,access_token,tasks"}, "limit": {"100"}}, &pages); err != nil {
		return "", err
	}
	var others []string
	for _, p := range pages.Data {
		if !p.is(f.page) {
			others = append(others, p.Name+" ("+p.ID+")")
			continue
		}
		if !slices.Contains(p.Tasks, "CREATE_CONTENT") {
			return "", text.Errorf("your user cannot publish on the page %s", p.Name)
		}
		return p.Token, f.valid(p.Token)
	}
	if len(others) == 0 {
		return "", text.Errorf("the token does not reach any page. Choose yours when you make it")
	}
	return "", text.Errorf("the token does not reach the page %s. It reaches %s", f.page, clip(strings.Join(others, ", "), 200))
}
