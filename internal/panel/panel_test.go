package panel

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

var ctx = context.Background()

const (
	token    = "123456789:AAsecretsecretsecretsecretsecret"
	ghostKey = "0123456789abcdef0123456789"
	title    = `<script>alert("x")</script> & más`
)

type world struct {
	*testing.T
	s      *service.Service
	panel  *httptest.Server
	remote *httptest.Server
	c      *http.Client
	log    bytes.Buffer
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{T: t}
	mux := http.NewServeMux()
	mux.HandleFunc("/ghost/api/content/posts/", func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != ghostKey {
			rw.WriteHeader(401)
			fmt.Fprint(rw, `{"errors":[{"message":"Unknown Content API Key","type":"UnauthorizedError"}]}`)
			return
		}
		fmt.Fprintf(rw, `{"posts":[{"id":"605360bbce93e1003bd6ddd0","title":%q,"url":"%s/a-post/","excerpt":"<img src=x>","published_at":"2026-12-24T10:00:00Z"}]}`, title, w.remote.URL)
	})
	mux.HandleFunc("/bot"+token+"/{method}", func(rw http.ResponseWriter, r *http.Request) {
		fmt.Fprint(rw, map[string]string{
			"getMe": `{"ok":true,"result":{"id":1,"username":"crossbot"}}`, "getChat": `{"ok":true,"result":{"type":"channel","title":"Testing"}}`,
			"getChatMember": `{"ok":true,"result":{"can_post_messages":true}}`,
		}[r.PathValue("method")])
	})
	mux.HandleFunc("GET /v1.0/me", func(rw http.ResponseWriter, r *http.Request) { fmt.Fprint(rw, `{"id":"17","username":"blog"}`) })
	mux.HandleFunc("GET /v1.0/debug_token", func(rw http.ResponseWriter, r *http.Request) {
		lasts := time.Hour
		if r.URL.Query().Get("input_token") == threadsLong {
			lasts = 60 * 24 * time.Hour
		}
		fmt.Fprintf(rw, `{"data":{"is_valid":true,"expires_at":%d,"scopes":["threads_basic","threads_content_publish"]}}`, time.Now().Add(lasts).Unix())
	})
	mux.HandleFunc("GET /access_token", func(rw http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(rw, `{"access_token":"%s","expires_in":5183944}`, threadsLong)
	})
	w.remote = httptest.NewServer(mux)
	t.Cleanup(w.remote.Close)

	db, err := store.Open(ctx, t.TempDir())
	w.check(err)
	t.Cleanup(func() { db.Close() })
	v, err := vault.FromBase64(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	w.check(err)
	w.check(db.Unlock(ctx, v))
	w.s = &service.Service{Store: db, HTTP: safehttp.New(safehttp.Options{AllowLocal: true}), TelegramAPI: w.remote.URL, BlueskyAPI: w.remote.URL, DiscordAPI: w.remote.URL, ThreadsAPI: w.remote.URL,
		Vault: func(context.Context) (*vault.Vault, error) { return v, nil }}
	w.panel = httptest.NewServer(New(w.s, slog.New(slog.NewTextHandler(&w.log, nil)), "test"))
	t.Cleanup(w.panel.Close)
	jar, _ := cookiejar.New(nil)
	w.c = &http.Client{Jar: jar}
	return w
}

func (w *world) check(err error) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
}

func (w *world) enter() {
	w.Helper()
	code, err := w.s.NewLink(ctx)
	w.check(err)
	if status, _ := w.post("/login", "code", code); status != 200 {
		w.Fatalf("login: %d", status)
	}
}

func (w *world) read(res *http.Response, err error) (int, string) {
	w.Helper()
	w.check(err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	w.check(err)
	for _, secret := range []string{token, "secretsecret", ghostKey} {
		if bytes.Contains(b, []byte(secret)) {
			w.Fatalf("%s shows a credential", res.Request.URL)
		}
	}
	if bytes.Contains(b, []byte("<script>alert")) || bytes.Contains(b, []byte("<img src=x")) {
		w.Fatalf("%s does not escape the content of the blog", res.Request.URL)
	}
	return res.StatusCode, string(b)
}

func (w *world) get(path string) (int, string) {
	w.Helper()
	return w.read(w.c.Get(w.panel.URL + path))
}

func (w *world) post(path string, form ...string) (int, string) {
	w.Helper()
	values := url.Values{}
	for i := 0; i < len(form); i += 2 {
		values.Add(form[i], form[i+1])
	}
	return w.read(w.c.PostForm(w.panel.URL+path, values))
}

func (w *world) has(page, part string) {
	w.Helper()
	if !strings.Contains(page, part) {
		w.Errorf("the page does not have %q:\n%s", part, regexp.MustCompile(`\s*\n\s*`).ReplaceAllString(page, "\n"))
	}
}

// connect leaves a blog, a channel and a live recipe.
func (w *world) connect() {
	w.Helper()
	_, page := w.post("/connect/ghost", "name", "blog", "address", w.remote.URL, "secret", ghostKey)
	w.has(page, "is saved. It works")
	_, page = w.post("/connect/telegram", "name", "channel", "address", "@testing", "secret", " "+token+"\n")
	w.has(page, "is saved. It works")
	_, page = w.post("/recipes/new", "name", "main", "from", "blog", "to", "channel", "delay", "10", "mode", "live", "template:channel", "<b>{title}</b>\r\n{url}")
	w.has(page, "goes out by itself")
}

func TestNothingIsSeenWithoutASession(t *testing.T) {
	w := newWorld(t)
	w.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, path := range []string{"/", "/history", "/recipes", "/recipes/1", "/connections", "/connections/1/secret", "/nothing"} {
		res, err := w.c.Get(w.panel.URL + path)
		w.check(err)
		if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/login" {
			t.Errorf("GET %s: %d", path, res.StatusCode)
		}
	}
	for _, path := range []string{"/pause", "/recipes/new", "/connect/ghost", "/deliveries/1/retry", "/alerts", "/preview", "/language"} {
		if status, _ := w.post(path); status != http.StatusSeeOther {
			t.Errorf("POST %s: %d", path, status)
		}
	}
	if paused, _ := queue.Paused(ctx, w.s.Store); paused {
		t.Error("somebody without a session paused the service")
	}
}

func TestALinkOpensThePanelOnce(t *testing.T) {
	w := newWorld(t)
	code, err := w.s.NewLink(ctx)
	w.check(err)
	res, err := w.c.PostForm(w.panel.URL+"/login", url.Values{"code": {code}})
	w.check(err)
	if res.Request.URL.Path != "/" || res.StatusCode != 200 {
		t.Fatalf("%s %d", res.Request.URL, res.StatusCode)
	}
	first := w.c.Jar
	w.c.Jar, _ = cookiejar.New(nil)
	if status, page := w.post("/login", "code", code); status != http.StatusForbidden {
		t.Errorf("the link worked twice: %d %s", status, page)
	}
	for _, bad := range []string{"", "x", strings.Repeat("a", 43)} {
		if status, _ := w.post("/login", "code", bad); status != http.StatusForbidden {
			t.Errorf("%q: %d", bad, status)
		}
	}
	// The code of a link is not a session, and signing out ends the session for good.
	u, _ := url.Parse(w.panel.URL)
	cookie := first.Cookies(u)[0]
	w.c.Jar = first
	w.post("/logout")
	w.c.Jar, _ = cookiejar.New(nil)
	w.c.Jar.SetCookies(u, []*http.Cookie{cookie})
	if _, page := w.get("/"); !strings.Contains(page, `id="login"`) {
		t.Error("the session still works after signing out")
	}
	link, _ := w.s.NewLink(ctx)
	w.c.Jar.SetCookies(u, []*http.Cookie{{Name: cookieName, Value: link}})
	if _, page := w.get("/"); !strings.Contains(page, `id="login"`) {
		t.Error("the code of a link works as a session")
	}
	if strings.Contains(w.log.String(), code) || strings.Contains(w.log.String(), cookie.Value) {
		t.Error("the log has a code")
	}
}

func TestOldLinksAndSessionsDoNotWork(t *testing.T) {
	w := newWorld(t)
	now := time.Now()
	w.check(w.s.Store.AddLink(ctx, []byte("old"), now.Add(-time.Second)))
	if ok, err := w.s.Store.UseLink(ctx, []byte("old"), []byte("s"), now, now.Add(time.Hour)); ok || err != nil {
		t.Error("an old link worked", err)
	}
	w.check(w.s.Store.AddLink(ctx, []byte("good"), now.Add(time.Minute)))
	if ok, _ := w.s.Store.UseLink(ctx, []byte("good"), []byte("s"), now, now.Add(time.Hour)); !ok {
		t.Error("a good link did not work")
	}
	if ok, _ := w.s.Store.ValidSession(ctx, []byte("s"), now.Add(time.Hour)); ok {
		t.Error("an old session works")
	}
}

func TestOtherSitesCannotUseThePanel(t *testing.T) {
	w := newWorld(t)
	w.enter()
	send := func(change func(*http.Request)) int {
		r, _ := http.NewRequest("POST", w.panel.URL+"/pause", nil)
		change(r)
		res, err := w.c.Do(r)
		w.check(err)
		return res.StatusCode
	}
	for name, change := range map[string]func(*http.Request){
		"another site":         func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"another port":         func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		"an old browser":       func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:3000") },
		"DNS rebinding":        func(r *http.Request) { r.Host = "evil.test" },
		"a name that looks ok": func(r *http.Request) { r.Host = "127.0.0.1.evil.test:8790" },
	} {
		if status := send(change); status != http.StatusForbidden && status != http.StatusMisdirectedRequest {
			t.Errorf("%s: %d", name, status)
		}
	}
	if paused, _ := queue.Paused(ctx, w.s.Store); paused {
		t.Fatal("another site paused the service")
	}
	if status := send(func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin"); r.Host = "localhost:9999" }); status != 200 {
		t.Errorf("the panel itself: %d", status)
	}
	res, err := w.c.Get(w.panel.URL + "/login")
	w.check(err)
	for name, part := range map[string]string{"Content-Security-Policy": "default-src 'none'", "X-Frame-Options": "DENY", "Cache-Control": "no-store"} {
		if !strings.Contains(res.Header.Get(name), part) {
			t.Errorf("%s: %q", name, res.Header.Get(name))
		}
	}
}

func TestFromNothingToARecipe(t *testing.T) {
	w := newWorld(t)
	w.enter()
	_, page := w.get("/")
	w.has(page, "Three steps to start")
	_, page = w.get("/connections")
	w.has(page, `href="/connect"`)
	_, page = w.get("/connect")
	w.has(page, `href="/connect/ghost"`)
	w.has(page, `href="/connect/telegram"`)
	for _, k := range service.Kinds {
		if logo(k.ID) == "" {
			t.Errorf("%s has no logo", k.Name)
		}
		status, form := w.get("/connect/" + k.ID)
		if status != 200 || !strings.Contains(form, k.Example) || !regexp.MustCompile(`<ol class="help">\s*(<li>[^<]+</li>){2,}\s*</ol>`).MatchString(form) {
			t.Errorf("%s has no complete form: %d", k.Name, status)
		}
	}
	status, page := w.post("/connect/ghost", "name", "blog", "address", w.remote.URL, "secret", "ffffffffffffffffffffffffff")
	w.has(page, "nothing was saved: Ghost: Unknown Content API Key")
	if status != http.StatusUnprocessableEntity {
		t.Errorf("status %d", status)
	}
	w.connect()
	_, page = w.get("/connections")
	w.has(page, "…cret")
	_, page = w.post("/connections/1/check")
	w.has(page, "blog works: latest post")
	_, page = w.post("/connections/2/remove", "confirmed", "yes")
	w.has(page, "remove the recipe first")

	_, page = w.get("/recipes/1")
	w.has(page, `<b>&lt;script&gt;`)
	for _, bad := range [][]string{
		{"name", "x", "from", "blog", "delay", "10"},
		{"name", "x", "from", "blog", "to", "channel", "delay", "-1"},
		{"name", "x", "from", "blog", "to", "channel", "delay", "1441"},
		{"name", strings.Repeat("long", 11), "from", "blog", "to", "channel", "delay", "1"},
		{"name", "main", "from", "blog", "to", "channel", "delay", "1"},
		{"name", "x", "from", "channel", "to", "channel", "delay", "1"},
		{"name", "x", "from", "blog", "to", "channel", "delay", "1", "template:channel", "<b>{url}"},
		{"name", "x", "from", "blog", "to", "channel", "delay", "1", "template:channel", "no link"},
	} {
		if status, _ := w.post("/recipes/new", bad...); status != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d", bad, status)
		}
	}
	_, page = w.post("/recipes/1", "name", "renamed", "to", "channel", "delay", "0", "exclude_tags", "a, b", "template:channel", "{url}")
	w.has(page, "Saved in dry run") // without a mode, the careful one
	r, err := w.s.Store.RecipeByID(ctx, 1)
	w.check(err)
	if r.Name != "renamed" || r.Delay != 0 || !r.DryRun || len(r.Filter.ExcludeTags) != 2 || r.Targets[0].Template != "{url}" {
		t.Errorf("%+v", r)
	}
	_, page = w.post("/preview", "name", "", "from", "blog", "to", "channel", "delay", "1", "template:channel", "<i>{title}</i> {url}", "tags", "other")
	w.has(page, "<i>&lt;script&gt;")
	w.has(page, "would not go out")
	if strings.Contains(page, "<html") {
		t.Error("the preview is a whole page")
	}
	_, page = w.post("/recipes/1/remove", "confirmed", "yes")
	w.has(page, "was removed")
}

func TestDeliveriesInThePanel(t *testing.T) {
	w := newWorld(t)
	w.enter()
	w.connect()
	_, page := w.post("/recipes/1/deliver", "confirmed", "yes")
	w.has(page, "is waiting in the summary")
	_, page = w.post("/recipes/1/deliver", "confirmed", "yes")
	w.has(page, "is not repeated")
	_, page = w.post("/deliveries/1/cancel")
	w.has(page, "Cancelled:")
	_, page = w.post("/deliveries/1/cancel")
	w.has(page, "only a pending delivery")
	_, page = w.get("/history")
	w.has(page, "Publish it")
	_, page = w.post("/deliveries/1/retry", "from", "history", "confirmed", "yes")
	w.has(page, "goes to channel now")

	if ok, err := w.s.Store.StartSending(ctx, 1); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := w.s.Store.Finish(ctx, 1, store.Sending, store.Doubtful, text.New("the service stopped while it was publishing")); err != nil {
		t.Fatal(err)
	}
	_, page = w.get("/")
	w.has(page, "It is not there")
	_, page = w.post("/deliveries/1/retry")
	w.has(page, "look there first")
	_, page = w.post("/deliveries/1/sent")
	w.has(page, "Saved as published")
	if d, _ := w.s.Store.Delivery(ctx, 1); d.State != store.Sent {
		t.Errorf("%+v", d)
	}

	_, page = w.post("/pause")
	w.has(page, "Everything is paused")
	_, page = w.post("/resume")
	w.has(page, "publishes again")
	_, page = w.post("/recipes/1/pause")
	w.has(page, "The recipe is paused")
	_, page = w.post("/recipes/1/resume")
	w.has(page, "The recipe works again")
	_, page = w.post("/alerts", "target", "channel")
	w.has(page, "New notices go to channel too")
	for _, path := range []string{"/recipes/99", "/recipes/x", "/nothing", "/history?state=x", "/connect/x"} {
		if status, _ := w.get(path); status != http.StatusNotFound {
			t.Errorf("%s: %d", path, status)
		}
	}
}

func TestSpanish(t *testing.T) {
	w := newWorld(t)
	w.enter()
	w.connect()
	_, page := w.post("/language", "lang", "es")
	w.has(page, `<html lang="es">`)
	for path, part := range map[string]string{"/": "En espera de salir", "/recipes": "Receta nueva", "/recipes/1": "Así se verá", "/connections": "Añadir conexión", "/connections/2": "Credencial nueva", "/connect": "Dónde se publica.", "/history": "Historial", "/connect/telegram": "Token del bot"} {
		_, page := w.get(path)
		w.has(page, part)
		if strings.Contains(page, "%!") {
			t.Errorf("%s has a badly filled text", path)
		}
	}
	_, page = w.post("/recipes/new", "name", "x", "from", "blog", "to", "channel", "delay", "1", "template:channel", "no")
	w.has(page, "channel: al texto le falta {url}")
}

func TestTheFirstStepsLeadToARecipe(t *testing.T) {
	w := newWorld(t)
	w.enter()
	_, page := w.get("/")
	w.has(page, `href="/connect?of=source">Go on`)
	// Without a name or https://, and with the name of a field that is wrong.
	status, page := w.post("/connect/telegram", "address", "bad chat", "secret", token)
	w.has(page, `id="address-error"`)
	w.has(page, `aria-describedby="address-hint address-error" aria-invalid="true" autofocus`)
	w.has(page, "<title>Error: ")
	if status != http.StatusUnprocessableEntity {
		t.Errorf("status %d", status)
	}
	_, page = w.post("/connect/telegram", "address", "@testing", "secret", token)
	w.has(page, "testing is saved. It works")
	w.has(page, `<h1>Add a connection</h1>`)
	if strings.Contains(page, `href="/connect/telegram"`) {
		t.Error("the step of the source shows the targets")
	}
	_, page = w.post("/connect/ghost", "name", "Mi Blog", "address", w.remote.URL, "secret", ghostKey)
	w.has(page, "mi-blog is saved")
	w.has(page, `<h1>New recipe</h1>`)
	_, page = w.post("/recipes/new", "from", "mi-blog", "to", "testing", "delay", "10", "mode", "live", "tags", "Inteligencia Artificial, #no-social, a_b")
	w.has(page, "mi-blog-testing")
	if strings.Contains(page, "Three steps") {
		t.Error("the first steps stay after the last one")
	}
	r, err := w.s.Store.RecipeByID(ctx, 1)
	w.check(err)
	if strings.Join(r.Filter.Tags, " ") != "inteligencia-artificial hash-no-social a_b" {
		t.Errorf("tags: %q", r.Filter.Tags)
	}

	// Later, a new connection offers a recipe and does not repeat a name.
	_, page = w.post("/connect/telegram", "address", "@testing", "secret", token)
	w.has(page, `href="/recipes/new?to=testing-2">Use it in a recipe`)
	_, page = w.get("/recipes/new?to=testing-2")
	w.has(page, `value="testing-2" checked`)

	// Renaming keeps the credential and the recipe.
	_, page = w.post("/connections/1/name", "name", "testing-2")
	w.has(page, "already in use")
	_, page = w.post("/connections/1/name", "name", "El canal")
	w.has(page, "Now it is called el-canal.")
	_, page = w.post("/connections/1/check")
	w.has(page, "el-canal works: ")
	if r, _ := w.s.Store.RecipeByID(ctx, 1); r.Targets[0].Name != "el-canal" {
		t.Errorf("%+v", r.Targets)
	}
	_, page = w.get("/connections/1")
	w.has(page, "cannot be removed while a recipe uses it")
	_, page = w.get("/connections/3")
	w.has(page, `action="/connections/3/remove"`)
	status, page = w.post("/connections/1/secret", "secret", "bad")
	w.has(page, `id="secret-error"`)
	if status != http.StatusUnprocessableEntity {
		t.Errorf("status %d", status)
	}
}

// Every question of a dialog is also asked by the server, with the same words, and nothing is done before.
func TestNothingImportantIsDoneByOneClick(t *testing.T) {
	w := newWorld(t)
	w.enter()
	w.connect()
	_, page := w.post("/connect/webhook-in", "address", "https://shop.example")
	secret := regexp.MustCompile(`whsec_[^<]+`).FindString(html.UnescapeString(page))
	w.post("/recipes/1/deliver", "confirmed", "yes")
	w.post("/recipes/1/pause")
	asks := regexp.MustCompile(`(?s)<form method="post" action="([^"]+)"([^>]*)>(.*?)</form>`)
	question := regexp.MustCompile(`data-confirm="([^"]+)"`)
	field := regexp.MustCompile(`name="([^"]+)" value="([^"]+)"`)
	seen := map[string]bool{}
	look := func(path string) {
		_, page := w.get(path)
		for _, m := range asks.FindAllStringSubmatch(page, -1) {
			q := question.FindStringSubmatch(m[2] + m[3])
			if q == nil {
				continue
			}
			var form []string
			for _, f := range field.FindAllStringSubmatch(m[3], -1) {
				if f[2] != "send" {
					form = append(form, f[1], f[2])
				}
			}
			_, answer := w.post(m[1], form...)
			w.has(answer, "Are you sure?")
			w.has(answer, "<p>"+q[1]+"</p>")
			w.has(answer, `action="`+m[1]+`"`)
			for i := 0; i < len(form); i += 2 {
				w.has(answer, fmt.Sprintf(`name="%s" value="%s"`, form[i], form[i+1]))
			}
			seen[regexp.MustCompile(`\d+`).ReplaceAllString(m[1], "N")] = true
		}
	}
	look("/recipes/1")
	look("/connections/3")
	if d, err := w.s.Store.Delivery(ctx, 1); err != nil || d.State != store.Pending {
		t.Errorf("a question changed the delivery: %+v %v", d, err)
	}
	c, err := w.s.Store.ConnectionByID(ctx, 3)
	w.check(err)
	v, err := w.s.Vault(ctx)
	w.check(err)
	if now, err := c.Secret(v); err != nil || now.Reveal() != secret {
		t.Errorf("a question changed the secret: %v", err)
	}
	w.post("/deliveries/1/cancel")
	look("/history")
	if len(seen) != 6 {
		t.Errorf("questions asked: %v", seen)
	}
	_, page = w.post("/connections/3/remove", "confirmed", "yes")
	w.has(page, "shop was removed")
}

const threadsLong = "THAAlongsecretsecretsecretsecretsecretZD"

func TestThreadsChangesATokenOfAnHour(t *testing.T) {
	w := newWorld(t)
	w.enter()
	const short = "THAAshortsecretsecretsecretsecretsecret"
	_, page := w.get("/connect/threads")
	w.has(page, `name="app_secret"`)
	status, page := w.post("/connect/threads", "address", "blog", "secret", short)
	w.has(page, "that token only lasts an hour")
	if status != http.StatusUnprocessableEntity {
		t.Errorf("status %d", status)
	}
	_, page = w.post("/connect/threads", "address", "blog", "secret", short, "app_secret", "0123456789abcdefsecret0123456789")
	w.has(page, "@blog can post on Threads")
	_, page = w.get("/connections")
	w.has(page, "It renews by itself before.")
	c, err := w.s.Connection(ctx, "blog")
	w.check(err)
	v, err := w.s.Vault(ctx)
	w.check(err)
	if s, err := c.Secret(v); err != nil || s.Reveal() != threadsLong {
		t.Errorf("the token of an hour was saved, or the secret of the app: %v", err)
	}
	_, page = w.post("/connections/1/secret", "secret", short)
	w.has(page, "that token only lasts an hour")
}
