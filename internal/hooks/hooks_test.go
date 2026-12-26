package hooks

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/vault"
	"github.com/Pepebits/crossbits/internal/webhook"
)

func TestIncomingWebhooks(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	v, err := vault.FromBase64(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	s := &service.Service{Store: db, HooksURL: "https://hooks.test/", Vault: func(context.Context) (*vault.Vault, error) { return v, nil }}
	secret := webhook.NewSecret()
	c, err := s.NewConnection(ctx, service.WebhookIn, "shop", "https://shop.test/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddConnection(ctx, c, secret); err != nil {
		t.Fatal(err)
	}
	other, _ := s.NewConnection(ctx, service.RSS, "feed", "https://shop.test/feed")
	if err := db.AddConnection(ctx, v, other, vault.NewSecret("")); err != nil {
		t.Fatal(err)
	}
	if u := s.HookURL(c); u != "https://hooks.test/in/shop" {
		t.Error(u)
	}
	var log bytes.Buffer
	h := New(s, slog.New(slog.NewTextHandler(&log, nil)))
	send := func(method, path, token, body string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	good := secret.Reveal()
	const body = `{"id":7,"title":"One","url":"https://shop.test/1"}`

	// Nobody without the secret learns anything, not even which addresses exist.
	_, unknown := send("POST", "/in/nobody", good, body)
	for _, x := range [][2]string{{"/in/shop", ""}, {"/in/shop", "x"}, {"/in/nobody", good}, {"/in/feed", ""}, {"/in/feed", good}} {
		if status, answer := send("POST", x[0], x[1], body); status != 401 || answer != unknown {
			t.Errorf("%s with %.9s: %d %s", x[0], x[1], status, answer)
		}
	}
	for _, x := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/in/shop", "", 405}, {"POST", "/", body, 404}, {"GET", "/login", "", 404}, {"POST", "/in/shop", strings.Repeat("a", maxBody+1), 413},
		{"POST", "/in/shop", "{", 422}, {"POST", "/in/shop", "[]", 422}, {"POST", "/in/shop", `{"title":"x"}`, 422}, {"POST", "/in/shop", `{"url":"https://shop.test/1"}`, 422},
		{"POST", "/in/shop", `{"title":"x","url":"https://evil.test/1"}`, 422}, {"POST", "/in/shop", `{"title":"x","url":"javascript:alert(1)"}`, 422},
		{"POST", "/in/shop", `{"title":"x","url":"https://shop.test@evil.test/"}`, 422}, {"POST", "/in/shop", `{"title":"<p></p>","url":"https://shop.test/1"}`, 422},
	} {
		if status, answer := send(x.method, x.path, good, x.body); status != x.want {
			t.Errorf("%s %s %.60s: %d %s", x.method, x.path, x.body, status, answer)
		}
	}
	if _, err := db.LatestItem(ctx, 1); err != store.ErrNotFound {
		t.Fatalf("something was saved: %v", err)
	}

	// The same id corrects the item and does not make it new again.
	send("POST", "/in/shop", good, body)
	before, err := db.LatestItem(ctx, 1)
	if err != nil || before.ExternalID != "7" || time.Since(before.PublishedAt) > time.Minute {
		t.Fatalf("%+v %v", before, err)
	}
	time.Sleep(5 * time.Millisecond)
	status, _ := send("POST", "/in/shop", good, `{"type":"x","data":{"id":"7","name":"Two <b>x</b>","link":"https://shop.test/2","description":"d","tags":"a, B c","authors":[{"name":"Ana"}],"image":"http://no.test/a.png"}}`)
	items, err := db.ItemsSince(ctx, 1, time.Time{})
	if status != http.StatusAccepted || err != nil || len(items) != 1 {
		t.Fatalf("%d %+v %v", status, items, err)
	}
	if i := items[0]; i.Title != "Two x" || i.URL != "https://shop.test/2" || i.Excerpt != "d" || len(i.Tags) != 2 || i.Tags[1].Slug != "b-c" || i.Authors[0].Name != "Ana" ||
		i.Image != "" || !i.PublishedAt.Equal(before.PublishedAt) {
		t.Errorf("%+v", i)
	}
	if strings.Contains(log.String(), good) {
		t.Error("the log has the secret")
	}
}
