package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestDemo leaves a service with invented data running, to look at the panel without publishing anything:
//
//	docker run --rm -p 127.0.0.1:8791:8791 -e CROSSBITS_DEMO=:8791 -v "$PWD:/src" -w /src golang:1.27-alpine \
//	  go test -buildvcs=false -count=1 -timeout 0 -v -run TestDemo ./cmd/crossbits
func TestDemo(t *testing.T) {
	address := os.Getenv("CROSSBITS_DEMO")
	if address == "" {
		t.Skip("only by hand, with CROSSBITS_DEMO")
	}
	t.Setenv("CROSSBITS_PANEL", address)
	w := newWorldNow(t)
	if os.Getenv("CROSSBITS_DEMO_EMPTY") != "" { // to walk the first steps
		w.publish()
		w.run("", "connection", "remove", "blog")
		w.run("", "connection", "remove", "channel")
		w.serve()
		t.Logf("blog: %s, with the key %s. Any chat works with the token %s. On Threads, @tecnonucleous with %s, or %s and %s", w.srv.URL, ghostKey, token, longToken, shortToken, appSecret)
		w.links(address)
	}
	post := func(title, excerpt string) {
		w.publish()
		w.mu.Lock()
		defer w.mu.Unlock()
		p := w.posts[len(w.posts)-1]
		p["title"], p["excerpt"], p["url"] = title, excerpt, fmt.Sprintf("%s/post-%d/", w.srv.URL, len(w.posts))
	}
	w.run("abcd-efgh-2345-6789", "connection", "add", "bluesky", "sky", "--handle", "@tecnonucleous.com")
	w.run("mastodon-token-for-the-demo", "connection", "add", "mastodon", "masto", "--url", w.srv.URL)
	w.run(webhook, "connection", "add", "discord", "community", "--channel", "#noticias")
	w.run(longToken, "connection", "add", "threads", "hilos", "--handle", "@tecnonucleous")
	w.run(pageToken, "connection", "add", "facebook", "pagina", "--page", "tecnonucleous")
	w.run(slackHook, "connection", "add", "slack", "equipo", "--channel", "#novedades")
	w.run(teamsHook, "connection", "add", "teams", "oficina", "--channel", "Canal general")
	w.run("", "connection", "add", "rss", "podcast", "--url", w.srv.URL+"/feed.xml")
	w.run("", "connection", "add", "webhook-in", "tienda", "--url", "https://tienda.example")
	w.run("", "connection", "add", "webhook-out", "n8n", "--url", w.srv.URL+"/receiver")
	w.run("", "recipe", "add", "blog-to-channel", "--from", "blog", "--to", "channel", "--delay", "0s")
	post("Feliz Navidad y gracias por seguir ahí", "")
	w.serve()
	w.wait("one published", w.state("sent"))
	fail := true
	w.mu.Lock()
	w.onSend = func() {
		if fail {
			panic(http.ErrAbortHandler)
		}
	}
	w.mu.Unlock()
	post("¿Vuestra web se cae cuando hay fútbol? Qué hacer con los bloqueos de Cloudflare", "Qué pasa, a quién afecta y qué se puede hacer.")
	w.run("", "deliver", "blog-to-channel", "--latest", "--now")
	w.wait("one in doubt", w.state("doubtful"))
	fail = false
	w.run("", "recipe", "set", "blog-to-channel", "--delay", "10m")
	post("SceneBits: una comunidad en español para los que construís", "Un sitio para enseñar lo que hacéis, preguntar y encontrar gente con las mismas ganas de trastear.")
	w.run("", "deliver", "blog-to-channel", "--latest")
	w.wait("one waiting", w.state("pending"))
	w.links(address)
}

// links prints a new way in before the last one is too old, until somebody stops the test.
func (w *world) links(address string) {
	for {
		link := strings.Fields(w.run("", "login"))[0]
		w.t.Log("panel: " + strings.Replace(link, ":8790", address, 1))
		time.Sleep(4 * time.Minute)
	}
}
