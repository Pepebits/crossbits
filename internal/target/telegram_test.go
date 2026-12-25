package target

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/vault"
)

const token = "123456789:AAsecretsecretsecretsecretsecret"

var item = source.Item{Title: "Tom & Jerry", URL: "https://blog.test/a/"}

func telegram(t *testing.T, h http.HandlerFunc) *Telegram {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewTelegram(safehttp.New(safehttp.Options{AllowLocal: true, Timeout: 300 * time.Millisecond}), srv.URL, "@testing")
}

func TestTelegramPublish(t *testing.T) {
	var got map[string]any
	chat := `"id":-1001234,"username":"testing"`
	tg := telegram(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/bot"+token+"/sendMessage" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		fmt.Fprintf(w, `{"ok":true,"result":{"message_id":7,"chat":{%s}}}`, chat)
	})
	post, err := tg.Render(item, tg.DefaultTemplate())
	if err != nil {
		t.Fatal(err)
	}
	r, err := tg.Publish(context.Background(), vault.NewSecret(token), post)
	if err != nil || r.ID != "7" || r.URL != "https://t.me/testing/7" {
		t.Fatalf("%+v, %v", r, err)
	}
	if got["text"] != "<b>Tom &amp; Jerry</b>\n\nhttps://blog.test/a/" || got["parse_mode"] != "HTML" || got["chat_id"] != "@testing" ||
		got["link_preview_options"].(map[string]any)["url"] != item.URL {
		t.Fatalf("request = %v", got)
	}
	chat = `"id":-1001234`
	if r, _ := tg.Publish(context.Background(), vault.NewSecret(token), post); r.URL != "https://t.me/c/1234/7" {
		t.Fatalf("link of a private channel: %s", r.URL)
	}
}

func TestTelegramOutcomes(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	for name, c := range map[string]struct {
		h     http.HandlerFunc
		want  Outcome
		after time.Duration
	}{
		"flood":            {answer(429, `{"ok":false,"description":"Too Many Requests","parameters":{"retry_after":77}}`), Retry, 77 * time.Second},
		"bad token":        {answer(401, `{"ok":false,"description":"Unauthorized"}`), Rejected, 0},
		"bad request":      {answer(400, `{"ok":false,"description":"can't parse entities"}`), Rejected, 0},
		"kicked":           {answer(403, `{"ok":false,"description":"bot was kicked"}`), Rejected, 0},
		"server error":     {answer(500, `{"ok":false,"description":"Internal Server Error"}`), Doubtful, 0},
		"bad gateway":      {answer(502, `<html>`), Doubtful, 0},
		"unreadable":       {answer(200, `{"ok":true,"resu`), Doubtful, 0},
		"connection cut":   {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, Doubtful, 0},
		"no answer":        {func(http.ResponseWriter, *http.Request) { time.Sleep(500 * time.Millisecond) }, Doubtful, 0},
		"followed nowhere": {answer(302, ``), Doubtful, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := telegram(t, c.h).Publish(context.Background(), vault.NewSecret(token), Post{Text: "x"})
			var e *Error
			if !errors.As(err, &e) || e.Outcome != c.want || e.After != c.after {
				t.Errorf("%#v", err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("the error shows the token: %v", err)
			}
		})
	}
	t.Run("not connected", func(t *testing.T) {
		tg := NewTelegram(safehttp.New(safehttp.Options{AllowLocal: true}), "http://127.0.0.1:1", "@testing")
		_, err := tg.Publish(context.Background(), vault.NewSecret(token), Post{Text: "x"})
		var e *Error
		if !errors.As(err, &e) || e.Outcome != Retry {
			t.Errorf("%v", err)
		}
	})
}

func TestTelegramCheck(t *testing.T) {
	member := `{"status":"administrator","can_post_messages":true,"can_promote_members":true}`
	tg := telegram(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			fmt.Fprint(w, `{"ok":true,"result":{"id":1,"username":"crossbot"}}`)
		case strings.HasSuffix(r.URL.Path, "/getChat"):
			fmt.Fprint(w, `{"ok":true,"result":{"type":"channel","title":"Testing"}}`)
		case strings.HasSuffix(r.URL.Path, "/getChatMember"):
			fmt.Fprintf(w, `{"ok":true,"result":%s}`, member)
		default:
			t.Errorf("Check called %s", r.URL.Path)
		}
	})
	got, err := tg.Check(context.Background(), vault.NewSecret(token))
	if err != nil || !strings.Contains(got.String(), "Testing") || !strings.Contains(got.String(), "promote_members") {
		t.Errorf("%q, %v", got, err)
	}
	member = `{"status":"member"}`
	if _, err := tg.Check(context.Background(), vault.NewSecret(token)); err == nil {
		t.Error("a bot without permission passed")
	}
}

func TestTelegramFormats(t *testing.T) {
	for _, bad := range []string{"", "123", "123456789:short", token + "/../x", "http://" + token} {
		if ValidTelegramToken(vault.NewSecret(bad)) == nil {
			t.Errorf("token %q was accepted", bad)
		}
	}
	for chat, ok := range map[string]bool{"@tecnonucleous": true, "-1001234567890": true, "123": true, "tecnonucleous": false, "@a b": false, "": false} {
		if (ValidTelegramChat(chat) == nil) != ok {
			t.Errorf("chat %q", chat)
		}
	}
}

func TestTelegramHTML(t *testing.T) {
	for in, want := range map[string]string{
		"<b>A</b> &amp; B\nhttps://a.test/x?a=1&amp;b=2": `<b>A</b> &amp; B` + "\n" + `<span class="link">https://a.test/x?a=1&amp;b=2</span>`,
		`<a href="https://a.test/">x</a>`:                `<span class="link">x</span>`,
		`<tg-spoiler>x</tg-spoiler>`:                     `<span class="spoiler">x</span>`,
		`<strong><em>x</em></strong> & y > z`:            `<b><i>x</i></b> &amp; y &gt; z`,
		`<blockquote expandable>x</blockquote>`:          `<blockquote>x</blockquote>`,
	} {
		if got, err := telegramHTML(in); err != nil || got != want {
			t.Errorf("%q = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{
		"<b>x", "x</b>", "<b><i>x</b></i>", "a < b", "<script>x</script>", "<img src=x>", `<b onclick="x">x</b>`,
		`<a href="javascript:alert(1)">x</a>`, `<a>x</a>`, `<span class="x">x</span>`, `<a href="https://a.test/" onclick="x">x</a>`, "<", "<b",
	} {
		if got, err := telegramHTML(bad); err == nil {
			t.Errorf("%q was accepted: %q", bad, got)
		}
	}
	tg := NewTelegram(nil, "", "@a")
	evil := source.Item{Title: `<script>alert(1)</script>`, URL: `https://a.test/"><img src=x>`}
	post, err := tg.Render(evil, "<b>{title}</b> {url}")
	if err != nil || strings.Contains(tg.Preview(post), "<script") || strings.Contains(tg.Preview(post), "<img") {
		t.Errorf("%q, %v", tg.Preview(post), err)
	}
}
