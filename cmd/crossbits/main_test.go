package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	token    = "123456789:AAsecretsecretsecretsecretsecret"
	ghostKey = "0123456789abcdef0123456789"
	webhook  = "https://discord.com/api/webhooks/123456789012345678/secretsecretsecretsecretsecretsecretsecretsecret"

	shortToken = "THAAshortsecretsecretsecretsecretsecret"
	longToken  = "THAAlongsecretsecretsecretsecretsecretZD"
	appSecret  = "0123456789abcdefsecret0123456789"

	pageToken  = "EAAGpagesecretsecretsecretsecretsecret"
	userToken  = "EAAGusershortsecretsecretsecretsecret"
	metaSecret = "0123456789abcdef0123456789abcdef"
	slackHook  = "https://hooks.slack.com/services/T00000000/B00000000/" + "secretsecretsecretsecret" // in two parts: it is invented, and GitHub takes it for a real one
	teamsHook  = "https://env.12.environment.api.powerplatform.com/powerautomate/automations/direct/workflows/abc/triggers/manual/paths/invoke?api-version=1&sig=secretsecret"
)

// The test binary also acts as crossbits, so the tests can kill a real process. The program that users get
// has no way to turn this on.
func TestMain(m *testing.M) {
	if telegram := os.Getenv("CROSSBITS_TEST_TELEGRAM"); telegram != "" {
		a := &app{out: os.Stdout, errOut: os.Stderr, in: os.Stdin, dir: os.Getenv("CROSSBITS_DATA"),
			keyFile: os.Getenv("CROSSBITS_KEY_FILE"), telegram: telegram, bluesky: telegram, discord: telegram, threads: telegram, facebook: telegram, slack: telegram, teams: telegram, allowLocal: true, tick: 20 * time.Millisecond,
			panel: env("CROSSBITS_PANEL", "off"), panelURL: "http://127.0.0.1:8790",
			hooks: env("CROSSBITS_HOOKS", "off"), hooksURL: "http://hooks.test"}
		ctx, stop := signalContext()
		defer stop()
		os.Exit(a.main(ctx, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// world is a fake blog, a fake Telegram and a data folder.
type world struct {
	t        *testing.T
	srv      *httptest.Server
	dir, key string

	mu       sync.Mutex
	posts    []map[string]any
	messages []string
	prepared string // on Threads, until it is published
	onGet    func() // while the post is read again
	onSend   func() // while the message is sent
	output   bytes.Buffer
}

func newWorld(t *testing.T) *world {
	t.Parallel()
	return newWorldNow(t)
}

func newWorldNow(t *testing.T) *world {
	w := &world{t: t, dir: t.TempDir()}
	w.key = filepath.Join(t.TempDir(), "key")
	w.writeKey(1)
	mux := http.NewServeMux()
	mux.HandleFunc("/ghost/api/content/posts/{id...}", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		posts, hook := append([]map[string]any{}, w.posts...), w.onGet
		w.mu.Unlock()
		if r.URL.Query().Get("key") != ghostKey {
			rw.WriteHeader(401)
			fmt.Fprint(rw, `{"errors":[{"message":"Unknown Content API Key","type":"UnauthorizedError"}]}`)
			return
		}
		if id := strings.Trim(r.PathValue("id"), "/"); id != "" {
			if hook != nil {
				hook()
			}
			posts = slices.DeleteFunc(posts, func(p map[string]any) bool { return p["id"] != id })
		} else if strings.HasSuffix(r.URL.Query().Get("order"), "desc") {
			slices.Reverse(posts)
		}
		json.NewEncoder(rw).Encode(map[string]any{"posts": posts})
	})
	mux.HandleFunc("/bot"+token+"/{method}", func(rw http.ResponseWriter, r *http.Request) {
		switch r.PathValue("method") {
		case "getMe":
			fmt.Fprint(rw, `{"ok":true,"result":{"id":1,"username":"crossbot"}}`)
		case "getChat":
			fmt.Fprint(rw, `{"ok":true,"result":{"type":"channel","title":"Testing"}}`)
		case "getChatMember":
			fmt.Fprint(rw, `{"ok":true,"result":{"can_post_messages":true}}`)
		case "sendMessage":
			var m struct{ Text string }
			json.NewDecoder(r.Body).Decode(&m)
			w.mu.Lock()
			w.messages = append(w.messages, m.Text)
			hook := w.onSend
			w.mu.Unlock()
			if hook != nil {
				hook()
			}
			fmt.Fprint(rw, `{"ok":true,"result":{"message_id":7,"chat":{"id":-1001,"username":"testing"}}}`)
		}
	})
	// The other networks. What is published there is kept as "network: text".
	keep := func(network, text string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.messages = append(w.messages, network+": "+text)
	}
	mux.HandleFunc("/xrpc/{method}", func(rw http.ResponseWriter, r *http.Request) {
		switch r.PathValue("method") {
		case "com.atproto.server.createSession":
			fmt.Fprint(rw, `{"accessJwt":"jwt","did":"did:plc:x","handle":"tecnonucleous.com"}`)
		case "com.atproto.repo.getRecord":
			rw.WriteHeader(400)
			fmt.Fprint(rw, `{"error":"RecordNotFound"}`)
		case "com.atproto.repo.createRecord":
			var m struct{ Record struct{ Text string } }
			json.NewDecoder(r.Body).Decode(&m)
			keep("bluesky", m.Record.Text)
			fmt.Fprint(rw, `{"uri":"at://x"}`)
		}
	})
	mux.HandleFunc("GET /api/v1/accounts/verify_credentials", func(rw http.ResponseWriter, r *http.Request) { fmt.Fprint(rw, `{"acct":"tecnonucleous"}`) })
	mux.HandleFunc("POST /api/v1/statuses", func(rw http.ResponseWriter, r *http.Request) {
		var m struct{ Status string }
		json.NewDecoder(r.Body).Decode(&m)
		if m.Status == "" {
			rw.WriteHeader(422)
			fmt.Fprint(rw, `{"error":"Validation failed: Text can't be blank"}`)
			return
		}
		keep("mastodon", m.Status)
		fmt.Fprintf(rw, `{"id":"1","url":"%s/@tecnonucleous/1"}`, w.srv.URL)
	})
	mux.HandleFunc("GET /v1.0/{what}", func(rw http.ResponseWriter, r *http.Request) {
		switch r.PathValue("what") {
		case "me":
			fmt.Fprint(rw, `{"id":"17","username":"tecnonucleous"}`)
		case "debug_token":
			lasts := 60 * 24 * time.Hour
			if r.URL.Query().Get("input_token") == shortToken {
				lasts = time.Hour
			}
			fmt.Fprintf(rw, `{"data":{"is_valid":true,"expires_at":%d,"scopes":["threads_basic","threads_content_publish"]}}`, time.Now().Add(lasts).Unix())
		case "18":
			fmt.Fprint(rw, `{"status":"FINISHED"}`)
		case "19":
			fmt.Fprint(rw, `{"permalink":"https://www.threads.com/@tecnonucleous/post/abc"}`)
		}
	})
	mux.HandleFunc("GET /access_token", func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("client_secret") != appSecret {
			rw.WriteHeader(400)
			fmt.Fprint(rw, `{"error":{"message":"Error validating client secret.","code":1}}`)
			return
		}
		fmt.Fprintf(rw, `{"access_token":"%s","expires_in":5183944}`, longToken)
	})
	mux.HandleFunc("POST /v1.0/17/threads", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.prepared = r.FormValue("text")
		w.mu.Unlock()
		fmt.Fprint(rw, `{"id":"18"}`)
	})
	mux.HandleFunc("POST /v1.0/17/threads_publish", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		text := w.prepared
		w.mu.Unlock()
		keep("threads", text)
		fmt.Fprint(rw, `{"id":"19"}`)
	})
	mux.HandleFunc("GET /v27.0/{what...}", func(rw http.ResponseWriter, r *http.Request) {
		switch r.PathValue("what") {
		case "me":
			fmt.Fprint(rw, `{"id":"55","name":"Tecnonucleous","username":"tecnonucleous"}`)
		case "debug_token":
			kind, until := "PAGE", int64(0)
			if r.URL.Query().Get("input_token") == userToken {
				kind, until = "USER", time.Now().Add(time.Hour).Unix()
			}
			fmt.Fprintf(rw, `{"data":{"app_id":"77","type":"%s","is_valid":true,"expires_at":%d,"scopes":["pages_manage_posts"]}}`, kind, until)
		case "oauth/access_token":
			fmt.Fprint(rw, `{"access_token":"EAAGuserlongsecretsecretsecretsecretse"}`)
		case "me/accounts":
			fmt.Fprintf(rw, `{"data":[{"id":"55","name":"Tecnonucleous","username":"tecnonucleous","access_token":"%s","tasks":["CREATE_CONTENT"]}]}`, pageToken)
		}
	})
	mux.HandleFunc("POST /v27.0/55/feed", func(rw http.ResponseWriter, r *http.Request) {
		var m struct{ Message string }
		json.NewDecoder(r.Body).Decode(&m)
		keep("facebook", m.Message)
		fmt.Fprint(rw, `{"id":"55_66"}`)
	})
	mux.HandleFunc("POST /services/", func(rw http.ResponseWriter, r *http.Request) {
		var m struct{ Text string }
		json.NewDecoder(r.Body).Decode(&m)
		if m.Text == "" {
			rw.WriteHeader(400)
			fmt.Fprint(rw, "no_text")
			return
		}
		keep("slack", m.Text)
		fmt.Fprint(rw, "ok")
	})
	mux.HandleFunc("POST /powerautomate/", func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		keep("teams", string(b))
		rw.WriteHeader(202)
	})
	mux.HandleFunc("/page", func(rw http.ResponseWriter, r *http.Request) {
		fmt.Fprint(rw, `<html><link rel="alternate" type="application/rss+xml" href="/feed.xml">`)
	})
	mux.HandleFunc("/feed.xml", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		fmt.Fprintf(rw, `<rss version="2.0"><channel><link>%s</link>`, w.srv.URL)
		for _, p := range w.posts {
			fmt.Fprintf(rw, "<item><title>Feed %s</title><link>%s</link><guid>%s</guid><pubDate>%s</pubDate></item>", p["title"], p["url"], p["id"], p["published_at"].(time.Time).Format(time.RFC1123Z))
		}
		fmt.Fprint(rw, `</channel></rss>`)
	})
	mux.HandleFunc("/receiver", func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method == "POST" {
			keep("webhook", r.Header.Get("webhook-signature")+" "+string(b))
		}
	})
	mux.HandleFunc("/webhooks/{id}/{token}", func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			fmt.Fprint(rw, `{"name":"CrossBits","guild_id":"5"}`)
			return
		}
		var m struct{ Content string }
		json.NewDecoder(r.Body).Decode(&m)
		keep("discord", m.Content)
		fmt.Fprint(rw, `{"id":"7","channel_id":"6"}`)
	})
	w.srv = httptest.NewServer(mux)
	t.Cleanup(w.srv.Close)
	w.run(ghostKey, "connection", "add", "ghost", "blog", "--url", w.srv.URL)
	w.run(token, "connection", "add", "telegram", "channel", "--chat", "@testing")
	return w
}

func (w *world) writeKey(fill byte) string {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
	if err := os.WriteFile(w.key, []byte(key+"\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	return key
}

func (w *world) command(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "CROSSBITS_TEST_TELEGRAM="+w.srv.URL, "CROSSBITS_DATA="+w.dir, "CROSSBITS_KEY_FILE="+w.key)
	return cmd
}

func (w *world) try(input string, args ...string) (string, error) {
	cmd := w.command(args...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	w.mu.Lock()
	w.output.Write(out)
	w.mu.Unlock()
	return string(out), err
}

func (w *world) run(input string, args ...string) string {
	w.t.Helper()
	out, err := w.try(input, args...)
	if err != nil {
		w.t.Fatalf("crossbits %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (w *world) publish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	id := fmt.Sprintf("605360bbce93e1003bd6dd%02d", len(w.posts))
	w.posts = append(w.posts, map[string]any{"id": id, "title": "A post", "url": w.srv.URL + "/a-post/", "published_at": time.Now().Add(time.Second)})
}

type locked struct{ w *world }

func (l locked) Write(p []byte) (int, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	return l.w.output.Write(p)
}

func (w *world) serve() *exec.Cmd {
	w.t.Helper()
	cmd := w.command("serve")
	cmd.Stderr = locked{w}
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd
}

func (w *world) kill(cmd *exec.Cmd) {
	cmd.Process.Signal(syscall.SIGKILL)
	cmd.Wait()
}

func (w *world) wait(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.t.Fatalf("it never happened: %s\n%s", what, w.output.String())
}

func (w *world) state(state string) func() bool {
	return func() bool { return strings.Contains(w.run("", "deliveries"), state) }
}

func (w *world) sent() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.messages)
}

// stays checks that some time later there is still one message.
func (w *world) stays(want int) {
	w.t.Helper()
	time.Sleep(300 * time.Millisecond)
	if n := w.sent(); n != want {
		w.t.Fatalf("%d messages, want %d", n, want)
	}
}

// block makes a hook that announces it was reached and waits.
func block() (hook func(), reached, release chan struct{}) {
	reached, release = make(chan struct{}, 10), make(chan struct{})
	return func() { reached <- struct{}{}; <-release }, reached, release
}

func (w *world) at(reached chan struct{}) {
	w.t.Helper()
	select {
	case <-reached:
	case <-time.After(15 * time.Second):
		w.t.Fatal("the service never got there")
	}
}

func TestKilledWhileItWaits(t *testing.T) {
	w := newWorld(t)
	w.run("", "recipe", "add", "main", "--from", "blog", "--to", "channel", "--delay", "2s")
	w.publish()
	s := w.serve()
	w.wait("queued", w.state("pending"))
	w.kill(s)
	w.serve()
	w.wait("sent", w.state("sent"))
	w.stays(1)
}

func TestKilledWhileItReadsThePostAgain(t *testing.T) {
	w := newWorld(t)
	w.run("", "recipe", "add", "main", "--from", "blog", "--to", "channel", "--delay", "0s")
	w.publish()
	hook, reached, release := block()
	w.onGet = hook
	s := w.serve()
	w.at(reached)
	w.kill(s)
	close(release)
	w.serve()
	w.wait("sent", w.state("sent"))
	w.stays(1)
}

func TestKilledWhileItSends(t *testing.T) {
	w := newWorld(t)
	w.run("", "recipe", "add", "main", "--from", "blog", "--to", "channel", "--delay", "0s")
	w.publish()
	hook, reached, release := block()
	w.onSend = hook
	s := w.serve()
	w.at(reached)
	w.kill(s)
	close(release)
	w.serve()
	w.wait("doubtful", w.state("doubtful"))
	w.stays(1)
	if out := w.run("", "status"); !strings.Contains(out, "may or may not") {
		t.Errorf("status does not tell: %s", out)
	}
	if out, err := w.try("", "retry", "1"); err == nil {
		t.Errorf("a doubtful delivery was retried without a word: %s", out)
	}
	w.run("", "mark-sent", "1")
	w.stays(1)
}

func TestStoppedWhileItSends(t *testing.T) {
	w := newWorld(t)
	w.run("", "recipe", "add", "main", "--from", "blog", "--to", "channel", "--delay", "0s")
	w.publish()
	hook, reached, release := block()
	w.onSend = hook
	s := w.serve()
	w.at(reached)
	s.Process.Signal(syscall.SIGTERM) // what `docker stop` and `docker restart` do
	time.Sleep(100 * time.Millisecond)
	close(release)
	if err := s.Wait(); err != nil {
		t.Fatalf("it did not stop well: %v", err)
	}
	w.serve()
	w.wait("sent", w.state("sent"))
	w.stays(1)
}

func TestKilledAfterItSends(t *testing.T) {
	w := newWorld(t)
	w.run("", "recipe", "add", "main", "--from", "blog", "--to", "channel", "--delay", "0s")
	w.publish()
	s := w.serve()
	w.wait("sent", w.state("sent"))
	w.kill(s)
	w.serve()
	w.stays(1)
}

func TestASecondServiceDoesNotStart(t *testing.T) {
	w := newWorld(t)
	w.serve()
	w.wait("started", func() bool { return !strings.Contains(w.run("", "status"), "never") })
	if out, err := w.try("", "serve"); err == nil || !strings.Contains(out, "already running") {
		t.Fatalf("%v %s", err, out)
	}
	w.run("", "healthcheck")
}

func TestCommands(t *testing.T) {
	w := newWorld(t)
	w.publish()
	if out, err := w.try("", "healthcheck"); err == nil {
		t.Errorf("healthy without a service: %s", out)
	}
	w.run("", "recipe", "add", "main", "--from", "blog", "--to", "channel", "--dry-run", "--template", `{title}\n{url}`)
	if out := w.run("", "test", "main"); !strings.Contains(out, "A post\n"+w.srv.URL) || w.sent() != 0 {
		t.Errorf("test: %s", out)
	}
	if out := w.run("", "deliver", "main", "--latest", "--now"); !strings.Contains(out, "dry-run") {
		t.Errorf("deliver: %s", out)
	}
	if out := w.run("", "deliver", "main", "--latest", "--now"); !strings.Contains(out, "already") {
		t.Errorf("deliver twice: %s", out)
	}
	w.serve()
	w.wait("dry run", func() bool { return strings.Contains(w.run("", "deliveries"), "dry-run") })
	w.stays(0)
	w.run("", "recipe", "set", "main", "--mode", "live", "--delay", "1m")
	w.run("", "retry", "1")
	w.wait("sent", w.state("https://t.me/testing/7"))
	w.stays(1)
	if out, err := w.try("", "retry", "1"); err == nil {
		t.Errorf("a published one was retried: %s", out)
	}

	for _, bad := range [][]string{
		{}, {"nothing"}, {"recipe", "add", "x"}, {"recipe", "add", "x", "--from", "channel", "--to", "channel"},
		{"recipe", "add", "x", "--from", "blog", "--to", "blog"}, {"recipe", "add", "x", "--from", "blog", "--to", "channel", "--delay", "-1m"},
		{"recipe", "add", "main", "--from", "blog", "--to", "channel"}, {"recipe", "set", "main"}, {"recipe", "set", "main", "--template", "no link"},
		{"recipe", "set", "main", "--mode", "other"}, {"connection", "remove", "blog"}, {"cancel", "1"}, {"cancel", "99"}, {"deliver", "main"},
		{"connection", "add", "ghost", "Bad Name", "--url", "https://a.test"}, {"alerts", "blog"}, {"mark-sent", "1"},
	} {
		if out, err := w.try("", bad...); err == nil {
			t.Errorf("%v was accepted: %s", bad, out)
		}
	}
	if out, err := w.try("ffffffffffffffffffffffffff", "connection", "secret", "blog"); err == nil || !strings.Contains(out, "nothing was changed") {
		t.Errorf("a wrong key was saved: %s", out)
	}
}

func TestNoCredentialIsEverPrinted(t *testing.T) {
	w := newWorld(t)
	w.run("", "recipe", "add", "main", "--from", "blog", "--to", "channel", "--delay", "0s")
	w.publish()
	w.onSend = func() { panic(http.ErrAbortHandler) }
	w.serve()
	w.wait("doubtful", w.state("doubtful"))
	if out := w.run("", "connection", "list"); !strings.Contains(out, "…cret") {
		t.Errorf("list: %s", out)
	}
	w.srv.CloseClientConnections()
	w.srv.Close() // errors with the address of both services
	for _, args := range [][]string{{"connection", "check", "blog"}, {"connection", "check", "channel"}, {"test", "main"}, {"status"}} {
		w.try("", args...)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if out := w.output.String(); strings.Contains(out, token) || strings.Contains(out, "secretsecret") || strings.Contains(out, ghostKey) {
		t.Fatalf("a credential was printed:\n%s", out)
	}
}

func TestRotateAndBackup(t *testing.T) {
	w := newWorld(t)
	old, err := os.ReadFile(w.key)
	if err != nil {
		t.Fatal(err)
	}
	next := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	w.run(next, "key", "rotate")
	if out, err := w.try("", "connection", "check", "blog"); err == nil {
		t.Fatalf("the old key still works: %s", out)
	}
	w.writeKey(2)
	w.run("", "connection", "check", "blog")

	cmd := w.command("backup")
	copied, err := cmd.Output()
	if err != nil || !bytes.HasPrefix(copied, []byte("SQLite format 3")) {
		t.Fatalf("backup: %v", err)
	}
	for _, secret := range [][]byte{[]byte("secretsecret"), []byte(ghostKey), bytes.TrimSpace(old), []byte(next)} {
		if bytes.Contains(copied, secret) {
			t.Error("the backup holds a credential or a key")
		}
	}
	if left, _ := filepath.Glob(filepath.Join(w.dir, "backup-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestMemory(t *testing.T) {
	if _, err := os.Stat("/proc/self/status"); err != nil {
		t.Skip("needs /proc")
	}
	w := newWorld(t)
	w.run("", "recipe", "add", "main", "--from", "blog", "--to", "channel", "--delay", "0s")
	w.publish()
	s := w.serve()
	w.wait("sent", w.state("sent"))
	time.Sleep(500 * time.Millisecond)
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", s.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(status)) {
		var kb int
		if n, _ := fmt.Sscanf(line, "VmHWM: %d kB", &kb); n == 1 {
			t.Logf("peak memory: %.1f MB", float64(kb)/1024)
			if kb > 40<<10 {
				t.Errorf("more than 40 MB")
			}
		}
	}
}

func TestOnePostGoesToEveryNetwork(t *testing.T) {
	w := newWorld(t)
	w.run("abcd-efgh-2345-6789", "connection", "add", "bluesky", "sky", "--handle", "tecnonucleous.com")
	w.run("a-token-of-mastodon", "connection", "add", "mastodon", "masto", "--url", w.srv.URL)
	w.run(webhook, "connection", "add", "discord", "community", "--channel", "news")
	if out, err := w.try(shortToken, "connection", "add", "threads", "hilos", "--handle", "tecnonucleous"); err == nil || !strings.Contains(out, "only lasts an hour") {
		t.Errorf("a token of an hour: %s", out)
	}
	if out, err := w.try(shortToken+" "+appSecret, "connection", "add", "threads", "hilos", "--handle", "somebody"); err == nil || !strings.Contains(out, "not of @somebody") {
		t.Errorf("the token of another account: %s", out)
	}
	w.run(shortToken+" "+appSecret, "connection", "add", "threads", "hilos", "--handle", "tecnonucleous")
	if out := w.run("", "connection", "list"); !strings.Contains(out, longToken[len(longToken)-4:]) {
		t.Errorf("which token was saved? %s", out)
	}
	w.run(userToken+" "+metaSecret, "connection", "add", "facebook", "page", "--page", "https://www.facebook.com/tecnonucleous")
	w.run(slackHook, "connection", "add", "slack", "work", "--channel", "news")
	w.run(teamsHook, "connection", "add", "teams", "office", "--channel", "Canal general")
	if out := w.run("", "connection", "list"); strings.Count(out, "…cret") < 4 || strings.Contains(out, "secretsecret") {
		t.Errorf("connections: %s", out)
	}
	w.run("", "recipe", "add", "all", "--from", "blog", "--to", "channel,sky,masto,community,hilos,page,work,office", "--delay", "0s")
	w.publish()
	w.serve()
	w.wait("all sent", func() bool {
		out := w.run("", "deliveries")
		return strings.Contains(out, "https://t.me/testing/7") && strings.Contains(out, "https://bsky.app/profile/tecnonucleous.com/post/") &&
			strings.Contains(out, "/@tecnonucleous/1") && strings.Contains(out, "https://discord.com/channels/5/6/7") && strings.Contains(out, "https://www.threads.com/@tecnonucleous/post/abc") &&
			strings.Contains(out, "https://www.facebook.com/55_66") && w.sent() == 8
	})
	w.stays(8)
	if out, err := w.try("", "alerts", "sky"); err == nil {
		t.Errorf("the notices would be public: %s", out)
	}
	for _, bad := range [][]string{
		{"connection", "add", "bluesky", "x", "--handle", "nobody"}, {"connection", "add", "mastodon", "x", "--url", "https://a.test/path"},
		{"connection", "add", "discord", "x", "--channel", "a b"}, {"connection", "add", "discord", "x"}, {"connection", "add", "x", "x"}, {"connection", "add"},
	} {
		if out, err := w.try(webhook, bad...); err == nil {
			t.Errorf("%v was accepted: %s", bad, out)
		}
	}
}

func TestAnyProgramCanBeTheSourceOrTheTarget(t *testing.T) {
	w := newWorldNow(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	t.Setenv("CROSSBITS_HOOKS", address)
	w.run("", "connection", "add", "rss", "feed", "--url", w.srv.URL+"/page")
	out := w.run("", "connection", "add", "webhook-in", "shop", "--url", "https://shop.test")
	secret := strings.Fields(out[strings.Index(out, "whsec_"):])[0]
	if !strings.Contains(out, "http://hooks.test/in/shop") {
		t.Errorf("where does it receive? %s", out)
	}
	w.run("", "connection", "add", "webhook-out", "n8n", "--url", w.srv.URL+"/receiver")
	w.run("", "recipe", "add", "one", "--from", "feed", "--to", "n8n", "--delay", "0s")
	w.run("", "recipe", "add", "two", "--from", "shop", "--to", "channel", "--delay", "0s")
	w.publish()
	w.serve()
	w.wait("the feed went out", func() bool { return w.sent() == 1 })
	send := func(token string) int {
		req, _ := http.NewRequest("POST", "http://"+address+"/in/shop", strings.NewReader(`{"title":"A <new> offer","link":"https://shop.test/offer"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	if s := send("wrong"); s != 401 {
		t.Errorf("a wrong secret: %d", s)
	}
	if s := send(secret); s != 202 {
		t.Fatalf("the right one: %d", s)
	}
	w.wait("the offer went out", func() bool { return w.sent() == 2 })
	if s := send(secret); s != 202 {
		t.Errorf("again: %d", s)
	}
	w.stays(2)
	w.mu.Lock()
	messages := strings.Join(w.messages, "\n")
	w.mu.Unlock()
	if !strings.Contains(messages, "webhook: v1,") || !strings.Contains(messages, `"title":"Feed A post"`) || !strings.Contains(messages, "<b>A offer</b>") {
		t.Errorf("messages: %s", messages)
	}
	again := w.run("", "connection", "secret", "shop")
	if s := send(secret); s != 401 || !strings.Contains(again, "whsec_") {
		t.Errorf("the old secret still works: %d", s)
	}
	if out, err := w.try("", "connection", "secret", "feed"); err == nil {
		t.Errorf("a feed has no credential: %s", out)
	}
	w.mu.Lock()
	logs := w.output.String()
	w.mu.Unlock()
	if strings.Count(logs, secret) != 1 {
		t.Errorf("the secret was shown %d times", strings.Count(logs, secret))
	}
}
