// Package panel is the web page that configures CrossBits. It is meant to be reached only through an SSH
// tunnel, and still checks everything as if anybody could reach it.
package panel

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/text"
)

//go:embed templates assets
var files embed.FS

const (
	cookieName = "crossbits_session"
	maxBody    = 64 << 10
)

type panel struct {
	*service.Service
	log       *slog.Logger
	version   string
	assets    string // hash of the assets, so a new version is never read from the browser's cache
	templates map[text.Lang]map[string]*template.Template

	mu      sync.Mutex
	flashes map[string]flash     // by session, shown once after a redirect
	latest  map[int64]cachedItem // by source, for the preview while somebody writes
}

type flash struct {
	Message text.Message
	Bad     bool
	Link    string // what usually comes next
	Do      text.Message
}

type cachedItem struct {
	item source.Item
	at   time.Time
}

// New returns the panel. Every page but the way in needs a session.
func New(s *service.Service, log *slog.Logger, version string) http.Handler {
	p := &panel{Service: s, log: log, version: version, flashes: map[string]flash{}, latest: map[int64]cachedItem{}}
	p.assets = assetsHash()
	p.templates = parseTemplates(p.assets)

	private := http.NewServeMux()
	for pattern, h := range map[string]func(*request) error{
		"GET /{$}":                      p.home,
		"POST /pause":                   p.pause,
		"POST /resume":                  p.resume,
		"POST /language":                p.language,
		"POST /logout":                  p.logout,
		"GET /history":                  p.history,
		"POST /deliveries/{id}/{do}":    p.delivery,
		"GET /recipes":                  p.recipes,
		"GET /recipes/new":              p.recipeNew,
		"POST /recipes/new":             p.recipeSave,
		"GET /recipes/{id}":             p.recipeEdit,
		"POST /recipes/{id}":            p.recipeSave,
		"POST /recipes/{id}/{do}":       p.recipeDo,
		"POST /preview":                 p.preview,
		"GET /connections":              p.connections,
		"GET /connect":                  p.connect,
		"GET /connect/{kind}":           p.connectionNew,
		"POST /connect/{kind}":          p.connectionAdd,
		"GET /connections/{id}":         p.connectionEdit,
		"POST /connections/{id}/name":   p.connectionRename,
		"POST /connections/{id}/secret": p.connectionReplace,
		"POST /connections/{id}/{do}":   p.connectionDo,
		"POST /alerts":                  p.alerts,
	} {
		private.HandleFunc(pattern, p.handle(h))
	}
	private.HandleFunc("/", p.handle(func(*request) error { return errNotFound }))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /assets/", p.asset)
	mux.HandleFunc("GET /login", p.handle(p.loginPage))
	mux.HandleFunc("POST /login", p.handle(p.login))
	mux.Handle("/", p.withSession(private))

	// SameSite does not tell two ports of the same host apart, so the origin is checked too.
	return p.protect(http.NewCrossOriginProtection().Handler(mux))
}

func assetsHash() string {
	h := sha256.New()
	fs.WalkDir(files, "assets", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := files.ReadFile(path)
			h.Write(b)
		}
		return err
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// ---------- protection ----------

// localHost accepts only the names of this computer. A page of another site that makes its own name point
// here (DNS rebinding) still sends its name.
func localHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func (p *panel) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; font-src 'self'; img-src 'self'; "+
			"connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if !localHost(r.Host) {
			http.Error(w, "Open the panel as http://127.0.0.1 or http://localhost.", http.StatusMisdirectedRequest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

func (p *panel) withSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok, err := p.ValidSession(r.Context(), session(r))
		if err != nil {
			p.log.Error("could not check a session", "error", err)
			http.Error(w, "Something failed. The service's log has the details.", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func session(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func setSession(w http.ResponseWriter, value string, maxAge int) {
	// Without Secure: the tunnel ends in plain http on 127.0.0.1, and some browsers would refuse the cookie.
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

// ---------- requests ----------

var errNotFound = text.Errorf("this page does not exist")

// request is one visit with its language.
type request struct {
	*http.Request
	w    http.ResponseWriter
	lang text.Lang
	ctx  context.Context
}

func (p *panel) handle(h func(*request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req := &request{Request: r, w: w, ctx: r.Context(), lang: p.languageOf(r)}
		err := h(req)
		if err == nil || req.ctx.Err() != nil {
			return
		}
		status := http.StatusInternalServerError
		message := text.New("something failed: the service's log has the details")
		if errors.Is(err, errNotFound) || errors.Is(err, store.ErrNotFound) {
			status, message = http.StatusNotFound, text.Of(errNotFound)
		} else {
			p.log.Error("the panel failed", "path", r.URL.Path, "error", err)
		}
		p.render(req, status, "error", "", message)
	}
}

func (p *panel) languageOf(r *http.Request) text.Lang {
	if lang, err := queue.Language(r.Context(), p.Store); err == nil && lang != "" {
		return lang
	}
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Accept-Language")), "es") {
		return text.Spanish
	}
	return text.English
}

// back ends an action: it returns to a page and says there how it went. An error that a person can fix is
// shown. Any other one goes on to handle.
func (p *panel) back(r *request, to string, done text.Message, err error) error {
	return p.backWith(r, to, flash{Message: done}, err)
}

func (p *panel) backWith(r *request, to string, f flash, err error) error {
	if err != nil {
		var known *text.Error
		var network *safehttp.Error
		if !errors.As(err, &known) && !errors.As(err, &network) {
			return err
		}
		f = flash{Message: text.Plain(text.ErrorIn(r.lang, err)), Bad: true}
	}
	p.mu.Lock()
	p.flashes[session(r.Request)] = f
	p.mu.Unlock()
	http.Redirect(r.w, r.Request, to, http.StatusSeeOther)
	return nil
}

func (p *panel) takeFlash(r *request) *flash {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := session(r.Request)
	f, ok := p.flashes[key]
	if !ok {
		return nil
	}
	delete(p.flashes, key)
	return &f
}

// ---------- the way in ----------

func (p *panel) loginPage(r *request) error {
	return p.render(r, http.StatusOK, "login", "", nil)
}

func (p *panel) login(r *request) error {
	code := strings.TrimSpace(r.PostFormValue("code"))
	code = code[strings.LastIndexByte(code, '#')+1:] // somebody pastes the whole link
	value, ok, err := p.Login(r.ctx, code)
	if err != nil {
		return err
	}
	if !ok {
		p.log.Warn("a panel link that is not valid was used")
		return p.render(r, http.StatusForbidden, "login", "", text.New("That link was already used or is too old. Ask for another one."))
	}
	p.log.Info("the panel was opened")
	setSession(r.w, value, int(service.SessionLife.Seconds()))
	http.Redirect(r.w, r.Request, "/", http.StatusSeeOther)
	return nil
}

func (p *panel) logout(r *request) error {
	if err := p.Logout(r.ctx, session(r.Request)); err != nil {
		return err
	}
	setSession(r.w, "", -1)
	http.Redirect(r.w, r.Request, "/login", http.StatusSeeOther)
	return nil
}

func (p *panel) language(r *request) error {
	lang := text.Lang(r.PostFormValue("lang"))
	if lang != text.Spanish && lang != text.English {
		return errNotFound
	}
	if err := queue.SetLanguage(r.ctx, p.Store, lang); err != nil {
		return err
	}
	http.Redirect(r.w, r.Request, "/", http.StatusSeeOther)
	return nil
}

func (p *panel) asset(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("v") == p.assets {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.FileServerFS(files).ServeHTTP(w, r)
}
