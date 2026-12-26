package target

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/vault"
)

func network4(t *testing.T, i int) (*network, Target, vault.Secret) {
	n := newNetwork(t, good())
	x := networks()[i]
	return n, x.target(n), vault.NewSecret(x.secret)
}

func TestFacebookPost(t *testing.T) {
	n, f, secret := network4(t, 4)
	post := rendered(t, f)
	r, err := f.Publish(t.Context(), secret, post)
	if err != nil || r.URL != "https://www.facebook.com/55_66" {
		t.Errorf("%+v %v", r, err)
	}
	if c := n.last(fPost); !strings.Contains(c.body, `"link":"https://blog.test/a_post_here/"`) || c.header.Get("Authorization") != "Bearer "+pageToken {
		t.Errorf("%+v", c)
	}
	n.answers[fMe] = `200 {"id":"9","name":"Another"}`
	if _, err := f.Publish(t.Context(), secret, post); err == nil || n.count(fPost) != 1 {
		t.Errorf("it published on another page: %v", err)
	}
}

func TestFacebookKeepsOnlyTheTokenOfThePage(t *testing.T) {
	const user, long, app = "EAAGusershortsecretsecretsecretsecret", "EAAGuserlongsecretsecretsecretsecretse", "0123456789abcdef0123456789abcdef"
	pages := `200 {"data":[{"id":"1","name":"Other","access_token":"x","tasks":["CREATE_CONTENT"]},{"id":"55","name":"The blog","username":"The.Blog","access_token":"` + pageToken + `","tasks":["CREATE_CONTENT"]}]}`
	for name, c := range map[string]struct {
		written, kind string
		lasts         time.Duration
		pages         string
		want          bool
		changes       int
		says          string
	}{
		"page":             {pageToken, "PAGE", 0, "", true, 0, ""},
		"page of an hour":  {pageToken, "PAGE", time.Hour, "", false, 0, "only lasts some hours"},
		"short":            {user, "USER", time.Hour, pages, false, 0, "secret of the app"},
		"short and secret": {user + " " + app, "USER", time.Hour, pages, true, 1, ""},
		"long":             {long, "USER", 60 * 24 * time.Hour, pages, true, 0, ""},
		"another page":     {long, "USER", 0, `200 {"data":[{"id":"1","name":"Other"}]}`, false, 0, "It reaches Other (1)"},
		"no page":          {long, "USER", 0, `200 {"data":[]}`, false, 0, "any page"},
		"may not publish":  {long, "USER", 0, strings.ReplaceAll(pages, "CREATE_CONTENT", "ANALYZE"), false, 0, "cannot publish"},
		"nothing":          {"", "", 0, "", false, 0, "does not look like"},
		"not a secret":     {user + " hello", "", 0, "", false, 0, "secret of a Facebook app"},
		"token of an app":  {"77|" + app + app, "", 0, "", false, 0, "does not look like"},
	} {
		n, f, _ := network4(t, 4)
		n.answers[fDebug] = facebookDebug(c.kind, c.lasts, "pages_manage_posts")
		n.answers[fPages], n.answers[fChange] = c.pages, `200 {"access_token":"`+long+`"}`
		n.during = func(what string) {
			if what == fPages { // from here on, it asks about the one of the page
				n.answers[fDebug] = facebookDebug("PAGE", 0, "pages_manage_posts")
			}
		}
		got, until, err := f.(Accepter).Accept(t.Context(), vault.NewSecret(c.written))
		if (err == nil) != c.want || n.count(fChange) != c.changes || c.want && (got.Reveal() != pageToken || !until.IsZero()) {
			t.Errorf("%s: until %s, %v", name, until, err)
		}
		if err != nil && (!strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "secretsecret")) {
			t.Errorf("%s: it says %v", name, err)
		}
	}
}

func TestSlackPost(t *testing.T) {
	n, s, secret := network4(t, 5)
	item := theItem()
	item.Title = "<!channel> A & B"
	post, err := s.Render(item, "*{title}* _new_ {url}")
	if err != nil || post.Text != "*&lt;!channel&gt; A &amp; B* _new_ https://blog.test/a_post_here/" {
		t.Errorf("%q %v", post.Text, err)
	}
	if p := s.Preview(post); p != `<b>&lt;!channel&gt; A &amp; B</b> <i>new</i> <span class="link">https://blog.test/a_post_here/</span>` {
		t.Error(p)
	}
	if _, err := s.Publish(t.Context(), secret, post); err != nil || strings.Contains(n.last(sPost).body, "<!channel>") {
		t.Errorf("%v %s", err, n.last(sPost).body)
	}
}

func TestTeamsPost(t *testing.T) {
	n, to, secret := network4(t, 6)
	item := theItem()
	item.URL, item.Image = "https://blog.test/a_(b)/", "https://blog.test/a.png"
	post, err := to.Render(item, "**{title}**\n\n{url} [Leer]({url})")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := to.Publish(t.Context(), secret, post); err != nil {
		t.Fatal(err)
	}
	b := n.last(wPost).body
	for _, part := range []string{`[https://blog.test/a\\_(b)/](https://blog.test/a_%28b%29/)`, `[Leer](https://blog.test/a_%28b%29/)`, `"url":"https://blog.test/a.png"`,
		`"contentType":"application/vnd.microsoft.card.adaptive"`, `\\*esto\\*`} {
		if !strings.Contains(b, part) {
			t.Errorf("no %s in %s", part, b)
		}
	}
	for _, bad := range []string{strings.Replace(teamsHook, "&sig=secretsecret", "", 1), strings.Replace(teamsHook, "https://", "http://", 1),
		strings.Replace(teamsHook, "powerplatform.com", "powerplatform.com.evil.test", 1), strings.Replace(teamsHook, ":443", ":8443", 1),
		strings.Replace(teamsHook, "https://", "https://a:b@", 1), strings.Replace(teamsHook, "/workflows/", "/x/", 1), "https://outlook.office.com/webhook/x?sig=1"} {
		_, err := to.Publish(t.Context(), vault.NewSecret(bad), post)
		var e *Error
		if !errors.As(err, &e) || e.Outcome != Rejected || n.count(wPost) != 1 {
			t.Errorf("accepted: %s", bad)
		}
	}
}
