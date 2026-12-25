package source

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/vault"
)

const key = "0123456789abcdef0123456789"

func ghost(t *testing.T, h http.HandlerFunc) *Ghost {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewGhost(safehttp.New(safehttp.Options{AllowLocal: true}), srv.URL, vault.NewSecret(key))
}

func post(id string) string {
	return fmt.Sprintf(`{"id":%q,"title":" Título & más ","url":"https://blog.test/%s/","excerpt":"x","published_at":"2026-12-24T15:42:40.000+01:00",
		"tags":[{"slug":"news","name":"News"}],"authors":[{"slug":"dani","name":"Dani"}]}`, id, id)
}

func TestGhostList(t *testing.T) {
	g := ghost(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/ghost/api/content/posts/" || q.Get("key") != key ||
			q.Get("filter") != "published_at:>'2026-12-23T10:00:00.000Z'" || q.Get("order") != "published_at asc" {
			t.Errorf("unexpected request %s", r.URL)
		}
		next := "null"
		if q.Get("page") == "1" {
			next = "2"
		}
		fmt.Fprintf(w, `{"posts":[%s],"meta":{"pagination":{"next":%s}}}`, post("p"+q.Get("page")), next)
	})
	items, err := g.List(context.Background(), time.Date(2026, 12, 23, 11, 0, 0, 0, time.FixedZone("CET", 3600)))
	if err != nil || len(items) != 2 || items[1].ExternalID != "p2" {
		t.Fatalf("List = %+v, %v", items, err)
	}
	i := items[0]
	if i.Title != "Título & más" || i.Tags[0].Slug != "news" || i.Authors[0].Name != "Dani" ||
		!i.PublishedAt.Equal(time.Date(2026, 12, 24, 14, 42, 40, 0, time.UTC)) {
		t.Fatalf("item = %+v", i)
	}
}

func TestGhostGet(t *testing.T) {
	var path string
	g := ghost(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		fmt.Fprintf(w, `{"posts":[%s]}`, post("a"))
	})
	for ref, want := range map[string]string{
		"605360bbce93e1003bd6ddd0": "/ghost/api/content/posts/605360bbce93e1003bd6ddd0/",
		"feliz-navidad-2026":       "/ghost/api/content/posts/slug/feliz-navidad-2026/",
	} {
		if _, err := g.Get(context.Background(), ref); err != nil || path != want {
			t.Errorf("%s: %s, %v", ref, path, err)
		}
	}
	path = ""
	if _, err := g.Get(context.Background(), "../../admin"); err == nil || path != "" {
		t.Error("a reference changed the path")
	}
}

func TestGhostErrors(t *testing.T) {
	ghostError := func(kind string) string { return `{"errors":[{"message":"m","type":"` + kind + `"}]}` }
	for _, c := range []struct {
		status int
		body   string
		want   error
	}{
		{401, ghostError("UnauthorizedError"), ErrAuth},
		{403, ghostError("NoPermissionError"), ErrAuth},
		{404, ghostError("NotFoundError"), ErrGone},
		{200, `{"posts":[]}`, ErrGone},
		{404, "<html>not found</html>", nil}, // from a proxy: it does not mean the post is gone
		{403, "<html>challenge</html>", nil},
		{429, ghostError("TooManyRequestsError"), nil},
		{503, "down", nil},
		{200, "<html>", nil},
		{301, "", nil},
	} {
		g := ghost(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			fmt.Fprint(w, c.body)
		})
		_, err := g.Get(context.Background(), "a-post")
		if err == nil || strings.Contains(err.Error(), key) {
			t.Fatalf("%d %s: %v", c.status, c.body, err)
		}
		if c.want != nil && !errors.Is(err, c.want) || c.want == nil && (errors.Is(err, ErrGone) || errors.Is(err, ErrAuth)) {
			t.Errorf("%d %s: %v", c.status, c.body, err)
		}
	}
}

func TestSameSite(t *testing.T) {
	for link, want := range map[string]bool{
		"https://blog.test/a/": true, "https://BLOG.test/a/": true, "http://blog.test/a/": false,
		"https://evil.test/a/": false, "https://blog.test.evil.test/": false, "https://blog.test@evil.test/": false,
		"https://evil@blog.test/": false, "https://blog.test:8443/": false, "/a/": false, "javascript:alert(1)": false, "": false,
	} {
		if SameSite("https://blog.test", link) != want {
			t.Errorf("SameSite(%q) = %v", link, !want)
		}
	}
}

func TestNormalizeURL(t *testing.T) {
	if u, err := NormalizeURL(" https://Blog.test/sub/ "); err != nil || u != "https://blog.test/sub" {
		t.Errorf("%q, %v", u, err)
	}
	for _, bad := range []string{"", "blog.test", "ftp://blog.test", "https://u:p@blog.test", "https://blog.test/?a=1"} {
		if _, err := NormalizeURL(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
