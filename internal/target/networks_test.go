package target

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/vault"
	"github.com/Pepebits/crossbits/internal/webhook"
)

type call struct {
	what   string // method and path
	header http.Header
	body   string
}

// network answers each "METHOD /path" with a status and a body, and keeps what it was asked.
type network struct {
	*httptest.Server
	answers map[string]string // "200 {…}", or "cut" to drop the connection
	calls   []call
	during  func(what string) // before it answers
}

func newNetwork(t *testing.T, answers map[string]string) *network {
	n := &network{answers: answers}
	n.Server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c := call{r.Method + " " + r.URL.Path, r.Header, string(b)}
		n.calls = append(n.calls, c)
		if n.during != nil {
			n.during(c.what)
		}
		answer, ok := n.answers[c.what]
		if !ok {
			t.Errorf("unexpected call: %s", c.what)
		}
		if answer == "cut" {
			panic(http.ErrAbortHandler)
		}
		status, body, _ := strings.Cut(answer, " ")
		code := 0
		fmt.Sscan(status, &code)
		rw.Header().Set("Retry-After", "90")
		rw.WriteHeader(code)
		io.WriteString(rw, body)
	}))
	t.Cleanup(n.Close)
	return n
}

func (n *network) count(what string) (c int) {
	for _, x := range n.calls {
		if x.what == what {
			c++
		}
	}
	return c
}

func (n *network) last(what string) call {
	for _, x := range slices.Backward(n.calls) {
		if x.what == what {
			return x
		}
	}
	return call{}
}

const (
	bLogin   = "POST /xrpc/com.atproto.server.createSession"
	bGet     = "GET /xrpc/com.atproto.repo.getRecord"
	bUpload  = "POST /xrpc/com.atproto.repo.uploadBlob"
	bCreate  = "POST /xrpc/com.atproto.repo.createRecord"
	mMe      = "GET /api/v1/accounts/verify_credentials"
	mPost    = "POST /api/v1/statuses"
	dGet     = "GET /webhooks/123456789012345678/" + hookToken
	dPost    = "POST /webhooks/123456789012345678/" + hookToken
	tMe      = "GET /v1.0/me"
	tDebug   = "GET /v1.0/debug_token"
	tPrepare = "POST /v1.0/17/threads"
	tStatus  = "GET /v1.0/18"
	tPublish = "POST /v1.0/17/threads_publish"
	tLink    = "GET /v1.0/19"
	tChange  = "GET /access_token"
	tRenew   = "GET /refresh_access_token"

	fMe       = "GET /v27.0/me"
	fDebug    = "GET /v27.0/debug_token"
	fPost     = "POST /v27.0/55/feed"
	fPages    = "GET /v27.0/me/accounts"
	fChange   = "GET /v27.0/oauth/access_token"
	sPost     = "POST /services/T00000000/B00000000/" + slackKey
	wPost     = "POST /powerautomate/automations/direct/workflows/abc/triggers/manual/paths/invoke"
	slackKey  = "secretsecretsecretsecret"
	pageToken = "EAAGpagesecretsecretsecretsecretsecret"
	teamsHook = "https://env.12.environment.api.powerplatform.com:443/powerautomate/automations/direct/workflows/abc/triggers/manual/paths/invoke?api-version=1&sig=secretsecret"

	threadsLong = "THAAlongsecretsecretsecretsecretsecretZD"
	hookToken   = "secretsecretsecretsecretsecretsecretsecretsecret"
	appPassword = "abcd-efgh-2345-6789"
	accessToken = "secret-access-token-of-mastodon"
)

var threadsToken60 = threadsDebug(60*24*time.Hour, "threads_basic,threads_content_publish")

func threadsDebug(lasts time.Duration, scopes string) string {
	return fmt.Sprintf(`200 {"data":{"is_valid":true,"expires_at":%d,"scopes":["%s"]}}`, time.Now().Add(lasts).Unix(), strings.ReplaceAll(scopes, ",", `","`))
}

// facebookDebug is what Facebook says about a token. One that lasts 0 never expires.
func facebookDebug(kind string, lasts time.Duration, scopes string) string {
	until := int64(0)
	if lasts != 0 {
		until = time.Now().Add(lasts).Unix()
	}
	return fmt.Sprintf(`200 {"data":{"app_id":"77","type":"%s","is_valid":true,"expires_at":%d,"scopes":["%s"]}}`, kind, until, scopes)
}

func good() map[string]string {
	return map[string]string{
		bLogin: `200 {"accessJwt":"jwt","did":"did:plc:x","handle":"blog.test","active":true}`, bGet: `400 {"error":"RecordNotFound"}`,
		bUpload: `200 {"blob":{"$type":"blob","size":3}}`, bCreate: `200 {"uri":"at://did:plc:x/app.bsky.feed.post/1"}`,
		mMe: `200 {"acct":"blog"}`, mPost: `200 {"id":"9","url":"https://elsewhere.test/@blog/9"}`,
		tMe: `200 {"id":"17","username":"blog"}`, tDebug: threadsToken60, tPrepare: `200 {"id":"18"}`, tStatus: `200 {"status":"FINISHED"}`,
		tPublish: `200 {"id":"19"}`, tLink: `200 {"permalink":"https://www.threads.com/@blog/post/x"}`,
		fMe: `200 {"id":"55","name":"The blog","username":"The.Blog"}`, fDebug: facebookDebug("PAGE", 0, "pages_manage_posts"), fPost: `200 {"id":"55_66"}`,
		sPost: "200 ok", wPost: "202 ", "HEAD /": "404 ",
		dGet: `200 {"name":"CrossBits","guild_id":"5"}`, dPost: `200 {"id":"7","channel_id":"6"}`,
	}
}

type tested struct {
	name    string
	target  func(n *network) Target
	secret  string
	publish string // the call that leaves a post behind
	before  string // one before it
}

func networks() []tested {
	client := safehttp.New(safehttp.Options{AllowLocal: true, Timeout: 2 * time.Second})
	return []tested{
		{"Bluesky", func(n *network) Target { return NewBluesky(client, n.URL, "@blog.test") }, appPassword, bCreate, bLogin},
		{"Mastodon", func(n *network) Target { return NewMastodon(client, n.URL) }, accessToken, mPost, ""},
		{"Discord", func(n *network) Target { return NewDiscord(client, n.URL) }, "https://discord.com/api/webhooks/123456789012345678/" + hookToken, dPost, dGet},
		{"Threads", func(n *network) Target {
			to := NewThreads(client, n.URL, "@blog")
			to.wait = time.Millisecond
			return to
		}, threadsLong, tPublish, tPrepare},
		{"Facebook", func(n *network) Target { return NewFacebook(client, n.URL, "theblog") }, pageToken, fPost, fMe},
		{"Slack", func(n *network) Target { return NewSlack(client, n.URL) }, "https://hooks.slack.com/services/T00000000/B00000000/" + slackKey, sPost, ""},
		{"Teams", func(n *network) Target { return NewTeams(client, n.URL) }, teamsHook, wPost, ""},
	}
}

func theItem() source.Item {
	return source.Item{Title: "¿Qué es *esto* de @alguien?", URL: "https://blog.test/a_post_here/", Excerpt: "Un <b>resumen</b>",
		Tags: []source.Term{{Slug: "ia", Name: "Inteligencia Artificial"}}, PublishedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
}

func rendered(t *testing.T, to Target) Post {
	t.Helper()
	post, err := to.Render(theItem(), "{title} {url} {tags}")
	if err != nil {
		t.Fatal(err)
	}
	post.Key = "crossbits-1-abc"
	return post
}

// The rule that avoids duplicates: only the request that publishes can be doubtful, and what failed for sure
// is told apart from what can be tried again.
func TestWhatEachFailureMeans(t *testing.T) {
	for _, x := range networks() {
		for _, c := range []struct {
			answer string
			before bool
			want   Outcome
		}{
			{"cut", false, Doubtful}, {"500 {}", false, Doubtful}, {"502 <html>", false, Doubtful}, {"408 {}", false, Doubtful}, {"200 <html>", false, Doubtful},
			{"429 {}", false, Retry}, {"400 {}", false, Rejected}, {"401 {}", false, Rejected}, {"404 {}", false, Rejected}, {"301 {}", false, Rejected},
			{"cut", true, Retry}, {"500 {}", true, Retry}, {"200 <html>", true, Retry}, {"429 {}", true, Retry}, {"401 {}", true, Rejected},
		} {
			if c.before && x.before == "" || c.answer == "200 <html>" && (x.name == "Slack" || x.name == "Teams") { // any 200 is a yes there
				continue
			}
			answers, broken := good(), x.publish
			if c.before {
				broken = x.before
			}
			answers[broken] = c.answer
			n := newNetwork(t, answers)
			to := x.target(n)
			_, err := to.Publish(t.Context(), vault.NewSecret(x.secret), rendered(t, to))
			var e *Error
			if !errors.As(err, &e) || e.Outcome != c.want {
				t.Errorf("%s, %s on %s: %v (%+v)", x.name, c.answer, broken, err, e)
				continue
			}
			if strings.HasPrefix(c.answer, "429") && e.After != 90*time.Second {
				t.Errorf("%s waits %s", x.name, e.After)
			}
			if c.before && n.count(x.publish) != 0 {
				t.Errorf("%s published after a failure on %s", x.name, broken)
			}
			if s := fmt.Sprintf("%v %+v", err, e); strings.Contains(s, "secret") || strings.Contains(s, appPassword) {
				t.Errorf("%s shows its credential: %s", x.name, s)
			}
		}
	}
}

func TestAWrongCredentialNeverLeaves(t *testing.T) {
	for _, x := range networks() {
		for _, bad := range []string{"", "the password of the account", "short", "https://evil.test/api/webhooks/123456789012345678/" + hookToken,
			"https://discord.com/api/webhooks/123456789012345678/" + hookToken + "/../x", "https://discord.com.evil.test/api/webhooks/123456789012345678/" + hookToken} {
			n := newNetwork(t, map[string]string{})
			to := x.target(n)
			if _, err := to.Check(t.Context(), vault.NewSecret(bad)); err == nil || len(n.calls) > 0 {
				t.Errorf("%s accepted %q: %v, %d calls", x.name, bad, err, len(n.calls))
			}
		}
	}
}

func TestCheckPublishesNothing(t *testing.T) {
	for _, x := range networks() {
		answers := good()
		answers[mPost] = `422 {"error":"Validation failed: Text can't be blank"}`
		answers[sPost] = "400 no_text"
		n := newNetwork(t, answers)
		if _, err := x.target(n).Check(t.Context(), vault.NewSecret(x.secret)); err != nil {
			t.Errorf("%s: %v", x.name, err)
		}
		if n.count(bCreate)+n.count(dPost)+n.count(tPrepare)+n.count(tPublish)+n.count(fPost)+n.count(wPost) > 0 ||
			n.count(sPost) > 0 && n.last(sPost).body != "{}" || n.count(mPost) > 0 && !strings.Contains(n.last(mPost).body, `"status":""`) {
			t.Errorf("%s: the check published something: %+v", x.name, n.calls)
		}
		answers[tDebug] = threadsDebug(60*24*time.Hour, "threads_basic")
		answers[bLogin], answers[mPost], answers[dGet] = `401 {"error":"AuthenticationRequired"}`, `403 {}`, `404 {"message":"Unknown Webhook"}`
		answers[fDebug], answers[sPost] = facebookDebug("PAGE", 0, "pages_show_list"), "404 no_team"
		if found, err := x.target(n).Check(t.Context(), vault.NewSecret(x.secret)); err == nil && x.name != "Teams" {
			t.Errorf("%s says it works: %s", x.name, found)
		}
	}
}

func TestBlueskyPost(t *testing.T) {
	n := newNetwork(t, good())
	n.answers["GET /content/images/size/w1200/2026/a.png"] = "302 "
	n.answers["GET /content/images/2026/a.png"] = "200 \x89PNG\r\n\x1a\n"
	b := networks()[0].target(n)
	post := rendered(t, b)
	post.Item.Image = n.URL + "/content/images/2026/a.png"
	r, err := b.Publish(t.Context(), vault.NewSecret(appPassword), post)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[234567a-j][234567a-z]{12}$`).MatchString(r.ID) || r.URL != "https://bsky.app/profile/blog.test/post/"+r.ID {
		t.Errorf("%+v", r)
	}
	var sent struct {
		Repo, Collection, Rkey string
		Record                 struct {
			Text, CreatedAt string
			Facets          []blueskyFacet
			Embed           struct{ External map[string]any }
		}
	}
	if err := json.Unmarshal([]byte(n.last(bCreate).body), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Repo != "did:plc:x" || sent.Rkey != r.ID || sent.Record.Text != post.Text || sent.Record.Embed.External["thumb"] == nil ||
		sent.Record.Embed.External["uri"] != post.Item.URL || n.last(bCreate).header.Get("Authorization") != "Bearer jwt" || n.last(bUpload).header.Get("Content-Type") != "image/png" {
		t.Errorf("%+v", sent)
	}
	var marked []string
	for _, f := range sent.Record.Facets {
		marked = append(marked, sent.Record.Text[f.Index.Start:f.Index.End])
	}
	if !slices.Equal(marked, []string{post.Item.URL, "#InteligenciaArtificial"}) {
		t.Errorf("marked: %q", marked)
	}

	// It went out and the answer was lost: trying again finds it.
	n.answers[bGet] = `200 {"uri":"at://did:plc:x/app.bsky.feed.post/1","value":{}}`
	again, err := b.Publish(t.Context(), vault.NewSecret(appPassword), post)
	if err != nil || again != r || n.count(bCreate) != 1 {
		t.Errorf("repeated: %+v %v, %d posts", again, err, n.count(bCreate))
	}
	other := post
	other.Key = "crossbits-2-abd"
	if blueskyKey(other) == r.ID {
		t.Error("two deliveries share a key")
	}

	// A picture that fails does not stop the post.
	n.answers[bGet], n.answers[bUpload] = `400 {"error":"RecordNotFound"}`, "500 {}"
	if _, err := b.Publish(t.Context(), vault.NewSecret(appPassword), post); err != nil || strings.Contains(n.last(bCreate).body, "thumb") {
		t.Errorf("without a picture: %v", err)
	}
}

func TestMastodonPost(t *testing.T) {
	n := newNetwork(t, good())
	m := networks()[1].target(n)
	post := rendered(t, m)
	r, err := m.Publish(t.Context(), vault.NewSecret(accessToken), post)
	if err != nil || r.ID != "9" || r.URL != "" { // a link to another site is not shown
		t.Errorf("%+v %v", r, err)
	}
	c := n.last(mPost)
	if c.header.Get("Idempotency-Key") != "crossbits-1-abc" || strings.Contains(c.body, "@alguien") || !strings.Contains(c.body, `"visibility":"public"`) || !strings.Contains(c.body, "a_post_here") {
		t.Errorf("%s %v", c.body, c.header)
	}
}

func TestDiscordPost(t *testing.T) {
	n := newNetwork(t, good())
	d := networks()[2].target(n)
	post, err := d.Render(theItem(), "**{title}** {url}")
	if err != nil || post.Text != `**¿Qué es \*esto\* de @alguien?** https://blog.test/a_post_here/` {
		t.Errorf("%q %v", post.Text, err)
	}
	if p := d.Preview(post); p != `<b>¿Qué es *esto* de @alguien?</b> <span class="link">https://blog.test/a_post_here/</span>` {
		t.Error(p)
	}
	r, err := d.Publish(t.Context(), vault.NewSecret(networks()[2].secret), post)
	if err != nil || r.URL != "https://discord.com/channels/5/6/7" || !strings.Contains(n.last(dPost).body, `"allowed_mentions":{"parse":[]}`) {
		t.Errorf("%+v %v %s", r, err, n.last(dPost).body)
	}
}

func TestPreviewsAreSafeAndPostsFit(t *testing.T) {
	item := theItem()
	item.Title = `<script>alert("x")</script> \<img src=x>` + strings.Repeat(" palabra_larga", 300)
	for _, x := range networks() {
		to := x.target(&network{Server: &httptest.Server{}})
		post, err := to.Render(item, to.DefaultTemplate())
		if err != nil || len([]rune(post.Text)) > to.Limits().MaxChars || !strings.HasSuffix(post.Text, item.URL) {
			t.Errorf("%s: %d characters, %v", x.name, len([]rune(post.Text)), err)
		}
		if p := regexp.MustCompile(`</?(b|i)>|<span class="link">|</span>`).ReplaceAllString(to.Preview(post), ""); strings.ContainsAny(p, "<>") {
			t.Errorf("%s is not safe: %s", x.name, p)
		}
	}
}

func TestAddresses(t *testing.T) {
	for _, c := range []struct {
		check    func(string) (string, error)
		in, want string
	}{
		{BlueskyAddress, "Blog.bsky.social", "@blog.bsky.social"}, {BlueskyAddress, "@blog.test", "@blog.test"}, {BlueskyAddress, "blog", ""}, {BlueskyAddress, "a b.c", ""},
		{MastodonAddress, "Mastodon.social", "https://mastodon.social"}, {MastodonAddress, "https://m.test/", "https://m.test"}, {MastodonAddress, "https://m.test/@me", ""},
		{MastodonAddress, "https://a:b@m.test", ""}, {MastodonAddress, "", ""}, {MastodonAddress, "ftp://m.test", ""},
		{ThreadsAddress, "Tecno.nucleous_", "@tecno.nucleous_"}, {ThreadsAddress, "@a b", ""}, {ThreadsAddress, "", ""}, {ThreadsAddress, "https://threads.com/@a", ""},
		{FacebookAddress, "https://www.facebook.com/The.Blog/", "The.Blog"}, {FacebookAddress, "facebook.com/blog?ref=x", "blog"}, {FacebookAddress, "@blog", "blog"},
		{FacebookAddress, "https://m.facebook.com/profile.php?id=123456", "123456"}, {FacebookAddress, "https://evil.test/blog", ""}, {FacebookAddress, "a b", ""}, {FacebookAddress, "", ""},
		{TeamsAddress, "Canal general ñ", "Canal general ñ"}, {TeamsAddress, "", ""}, {TeamsAddress, "a\nb", ""},
		{DiscordAddress, "news", "#news"}, {DiscordAddress, "#noticias-ñ", "#noticias-ñ"}, {DiscordAddress, "a b", ""}, {DiscordAddress, "", ""},
	} {
		if got, err := c.check(c.in); got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%q: %q %v", c.in, got, err)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name, value string
		want        time.Duration
	}{
		{"Retry-After", "1.5", 1500 * time.Millisecond}, {"Retry-After", "1e300", 24 * time.Hour}, {"Retry-After", "-5", 0}, {"Retry-After", "NaN", 0},
		{"RateLimit-Reset", fmt.Sprint(now.Add(time.Minute).Unix()), time.Minute}, {"X-RateLimit-Reset", "2026-12-26T10:05:00Z", 5 * time.Minute}, {"X", "", 0},
	} {
		if got := retryAfter(http.Header{http.CanonicalHeaderKey(c.name): {c.value}}, now); got != c.want {
			t.Errorf("%s %s: %s", c.name, c.value, got)
		}
	}
}

func TestWebhookOut(t *testing.T) {
	secret := webhook.NewSecret()
	for answer, want := range map[string]Outcome{"cut": Doubtful, "500 x": Doubtful, "429 x": Retry, "404 x": Rejected, "302 x": Rejected, "204 ": -1, "200 <html>": -1} {
		n := newNetwork(t, map[string]string{"POST /hook": answer, "HEAD /hook": "404 "})
		w := NewWebhook(safehttp.New(safehttp.Options{AllowLocal: true}), n.URL+"/hook")
		if _, err := w.Check(t.Context(), secret); err != nil || n.count("POST /hook") != 0 {
			t.Errorf("check: %v, %d messages", err, n.count("POST /hook"))
		}
		_, err := w.Publish(t.Context(), secret, rendered(t, w))
		var e *Error
		if (want < 0) != (err == nil) || err != nil && (!errors.As(err, &e) || e.Outcome != want) {
			t.Errorf("%s: %v", answer, err)
		}
		c := n.last("POST /hook")
		if !webhook.Verify(secret, c.header, time.Now(), []byte(c.body)) || c.header.Get("webhook-id") != "crossbits-1-abc" ||
			!strings.Contains(c.body, `"url":"https://blog.test/a_post_here/"`) {
			t.Errorf("message: %v %s", c.header, c.body)
		}
	}
}
