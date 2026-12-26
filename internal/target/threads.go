package target

import (
	"context"
	"encoding/json"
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

const ThreadsAPI = "https://graph.threads.com"

var (
	threadsHandle    = regexp.MustCompile(`^@[a-z0-9._]{1,30}$`)
	threadsToken     = regexp.MustCompile(`^[A-Za-z0-9_-]{30,1000}$`)
	threadsAppSecret = regexp.MustCompile(`^[A-Za-z0-9]{16,128}$`)
	threadsMention   = regexp.MustCompile(`@([A-Za-z0-9_])`)
)

// Threads posts in one account, with a token of an app of the same person.
type Threads struct {
	api
	base   string
	handle string
	wait   time.Duration // between two looks at a post that Threads is preparing
}

func NewThreads(client *safehttp.Client, base, address string) *Threads {
	return &Threads{api: api{http: client, name: "Threads", describe: threadsError, again: threadsAgain}, base: base,
		handle: strings.TrimPrefix(address, "@"), wait: time.Second}
}

type threadsFailure struct {
	Error struct {
		Message   string `json:"message"`
		Detail    string `json:"error_user_msg"`
		Code      int    `json:"code"`
		Transient bool   `json:"is_transient"`
	} `json:"error"`
}

func threadsError(b []byte) string {
	var f threadsFailure
	json.Unmarshal(b, &f)
	if f.Error.Detail != "" {
		return f.Error.Detail
	}
	return f.Error.Message
}

// threadsAgain finds the failures that pass with time, because Meta answers 400 to them too.
func threadsAgain(b []byte) (limited, transient bool) {
	var f threadsFailure
	json.Unmarshal(b, &f)
	return slices.Contains([]int{4, 17, 32, 613}, f.Error.Code), f.Error.Transient
}

// ThreadsAddress returns an account as @name.
func ThreadsAddress(handle string) (string, error) {
	handle = "@" + strings.ToLower(strings.TrimPrefix(handle, "@"))
	if !threadsHandle.MatchString(handle) {
		return "", text.Errorf("the account must look like @name")
	}
	return handle, nil
}

func (t *Threads) Limits() Limits { return Limits{MaxChars: 500, PerDay: 20} }

func (t *Threads) DefaultTemplate() recipe.Template { return "{title}\n\n{url}" }

func (t *Threads) Render(item source.Item, tpl recipe.Template) (Post, error) {
	limit := t.Limits().MaxChars
	for max := limit; ; {
		out, err := tpl.Render(item, max, func(s string) string {
			if s == item.URL {
				return s
			}
			// A name such as @somebody in a title would call that person. An invisible space avoids it.
			return threadsMention.ReplaceAllString(s, "@\u200b$1")
		})
		if err != nil {
			return Post{}, text.Errorf("the text does not fit in %s characters", limit)
		}
		over := threadsLength(out) - limit
		if over <= 0 {
			return Post{Text: out, Item: item}, nil
		}
		max -= over
	}
}

// threadsLength counts as Threads does: an emoji takes as many characters as bytes. When in doubt, it counts more.
func threadsLength(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case r > 0xFFFF:
			n += 4
		case r >= 0x2190 && r <= 0x2BFF, r == 0x200D, r == 0x20E3, r >= 0xFE00 && r <= 0xFE0F:
			n += 3
		default:
			n++
		}
	}
	return n
}

func (t *Threads) Preview(post Post) string { return plainHTML(post.Text) }

func (t *Threads) get(ctx context.Context, token, path string, query url.Values, out any) error {
	return t.do(ctx, safehttp.Request{Method: http.MethodGet, URL: t.base + path + "?" + query.Encode(),
		Header: map[string]string{"Authorization": "Bearer " + token}}, false, out)
}

func (t *Threads) post(ctx context.Context, token, path string, form url.Values, publishes bool) (id string, err error) {
	var made struct {
		ID string `json:"id"`
	}
	err = t.do(ctx, safehttp.Request{Method: http.MethodPost, URL: t.base + path, Body: []byte(form.Encode()), Header: map[string]string{
		"Authorization": "Bearer " + token, "Content-Type": "application/x-www-form-urlencoded"}}, publishes, &made)
	return made.ID, err
}

func (t *Threads) unclear() error {
	return &Error{Outcome: Retry, Err: text.Errorf("%s accepted it but its answer was not understood", t.name)}
}

type threadsAccount struct {
	ID   string `json:"id"`
	Name string `json:"username"`
}

func (t *Threads) account(ctx context.Context, cred vault.Secret) (token string, me threadsAccount, err error) {
	token = cred.Reveal()
	if !threadsToken.MatchString(token) {
		return "", me, &Error{Outcome: Rejected, Err: text.Errorf("that does not look like an access token of Threads")}
	}
	err = t.get(ctx, token, "/v1.0/me", url.Values{"fields": {"id,username"}}, &me)
	if err == nil && me.ID == "" {
		err = t.unclear()
	}
	return token, me, err
}

// Publish prepares the post first and then publishes it. Threads keeps what it prepared under an id, so after a
// lost answer it can say whether that one went out.
func (t *Threads) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	token, me, err := t.account(ctx, cred)
	if err != nil {
		return Result{}, err
	}
	home := "/v1.0/" + url.PathEscape(me.ID)
	form := url.Values{"media_type": {"TEXT"}, "text": {post.Text}}
	if post.Item.URL != "" {
		form.Set("link_attachment", post.Item.URL)
	}
	prepared, err := t.post(ctx, token, home+"/threads", form, false)
	if err == nil && prepared == "" {
		err = t.unclear()
	}
	if err != nil {
		return Result{}, err
	}
	if err := t.ready(ctx, token, prepared); err != nil {
		return Result{}, err
	}
	send := func() (string, error) {
		return t.post(ctx, token, home+"/threads_publish", url.Values{"creation_id": {prepared}}, true)
	}
	id, err := send()
	if e, ok := err.(*Error); ok && e.Outcome == Doubtful {
		if status, _, err2 := t.status(ctx, token, prepared); err2 != nil || status != "PUBLISHED" {
			return Result{}, err
		}
		id, _ = send() // once it is published, this only returns its id
	} else if err != nil {
		return Result{}, err
	}
	return Result{ID: id, URL: t.link(ctx, token, id)}, nil
}

func (t *Threads) status(ctx context.Context, token, prepared string) (status, problem string, err error) {
	var s struct {
		Status  string `json:"status"`
		Problem string `json:"error_message"`
	}
	err = t.get(ctx, token, "/v1.0/"+url.PathEscape(prepared), url.Values{"fields": {"status,error_message"}}, &s)
	return s.Status, s.Problem, err
}

// ready waits until what was prepared can be published. A text usually takes less than a second.
func (t *Threads) ready(ctx context.Context, token, prepared string) error {
	for range 8 {
		status, problem, err := t.status(ctx, token, prepared)
		switch {
		case err != nil:
			return err
		case status == "FINISHED":
			return nil
		case status == "ERROR" || status == "EXPIRED":
			return &Error{Outcome: Rejected, Err: text.Errorf("Threads could not prepare the post: %s", strings.TrimSpace(status+" "+problem))}
		}
		select {
		case <-ctx.Done():
		case <-time.After(t.wait):
		}
	}
	return &Error{Outcome: Retry, Err: text.Errorf("Threads is taking too long to prepare the post")}
}

// link asks for the address of a post. Without it, the post is published all the same.
func (t *Threads) link(ctx context.Context, token, id string) string {
	if id == "" {
		return ""
	}
	var p struct {
		Link string `json:"permalink"`
	}
	t.get(ctx, token, "/v1.0/"+url.PathEscape(id), url.Values{"fields": {"permalink"}}, &p)
	for _, site := range []string{"https://www.threads.com", "https://www.threads.net"} {
		if source.SameSite(site, p.Link) {
			return p.Link
		}
	}
	return ""
}

type threadsGrant struct {
	Valid   bool     `json:"is_valid"`
	Expires int64    `json:"expires_at"`
	Scopes  []string `json:"scopes"`
}

func (t *Threads) grant(ctx context.Context, token string) (g threadsGrant, err error) {
	var answer struct {
		Data *threadsGrant `json:"data"`
	}
	answer.Data = &g
	err = t.get(ctx, token, "/v1.0/debug_token", url.Values{"input_token": {token}}, &answer)
	if err == nil && !g.Valid {
		err = &Error{Outcome: Rejected, Err: text.Errorf("Threads says that the token is not valid any more")}
	}
	return g, err
}

func (t *Threads) Check(ctx context.Context, cred vault.Secret) (text.Message, error) {
	token, me, err := t.account(ctx, cred)
	if err != nil {
		return text.Message{}, err
	}
	if !strings.EqualFold(me.Name, t.handle) {
		return text.Message{}, text.Errorf("the token is of @%s, not of @%s", me.Name, t.handle)
	}
	g, err := t.grant(ctx, token)
	if err != nil {
		return text.Message{}, err
	}
	if need := "threads_content_publish"; !slices.Contains(g.Scopes, need) {
		return text.Message{}, text.Errorf("the token needs the permission %s", need)
	}
	return text.New("@%s can post on %s", me.Name, t.name), nil
}

// Accept takes a token, alone or followed by the secret of the app. Meta gives some that last an hour, and the
// secret is what changes one of those for another of 60 days. The secret is not kept.
func (t *Threads) Accept(ctx context.Context, written vault.Secret) (vault.Secret, time.Time, error) {
	parts := strings.Fields(written.Reveal())
	if len(parts) == 0 || len(parts) > 2 || !threadsToken.MatchString(parts[0]) {
		return vault.Secret{}, time.Time{}, text.Errorf("that does not look like an access token of Threads")
	}
	if len(parts) == 2 && !threadsAppSecret.MatchString(parts[1]) {
		return vault.Secret{}, time.Time{}, text.Errorf("that does not look like the secret of a Threads app")
	}
	g, err := t.grant(ctx, parts[0])
	if err != nil {
		return vault.Secret{}, time.Time{}, err
	}
	if expires := time.Unix(g.Expires, 0); time.Until(expires) > 24*time.Hour {
		return vault.NewSecret(parts[0]), expires, nil
	}
	if len(parts) == 1 {
		return vault.Secret{}, time.Time{}, text.Errorf("that token only lasts an hour. Write the secret of the Threads app too and CrossBits changes it for one of 60 days")
	}
	return t.longer(ctx, "/access_token", url.Values{"grant_type": {"th_exchange_token"}, "client_secret": {parts[1]}, "access_token": {parts[0]}})
}

func (t *Threads) Renew(ctx context.Context, cred vault.Secret) (vault.Secret, time.Time, error) {
	return t.longer(ctx, "/refresh_access_token", url.Values{"grant_type": {"th_refresh_token"}, "access_token": {cred.Reveal()}})
}

func (t *Threads) longer(ctx context.Context, path string, query url.Values) (vault.Secret, time.Time, error) {
	var made struct {
		Token   string `json:"access_token"`
		Seconds int64  `json:"expires_in"`
	}
	err := t.do(ctx, safehttp.Request{Method: http.MethodGet, URL: t.base + path + "?" + query.Encode()}, false, &made)
	if err == nil && (!threadsToken.MatchString(made.Token) || made.Seconds <= 0) {
		err = t.unclear()
	}
	if err != nil {
		return vault.Secret{}, time.Time{}, err
	}
	return vault.NewSecret(made.Token), time.Now().Add(time.Duration(made.Seconds) * time.Second), nil
}
