package panel

import (
	"bytes"
	"html/template"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/text"
)

// view is what every page gets.
type view struct {
	Lang     text.Lang
	Section  string // the open item of the menu
	Flash    *flash
	Paused   bool
	Problems int
	Year     int
	Version  string
	Data     any
}

var pages = []string{"login", "error", "home", "history", "recipes", "recipe", "connections", "connection", "connect", "secret"}

func parseTemplates(assets string) map[text.Lang]map[string]*template.Template {
	out := map[text.Lang]map[string]*template.Template{}
	for _, lang := range []text.Lang{text.English, text.Spanish} {
		out[lang] = map[string]*template.Template{}
		funcs := template.FuncMap{
			"t":     func(format string, args ...any) string { return text.New(format, args...).In(lang) },
			"msg":   func(m text.Message) string { return m.In(lang) },
			"asset": func(name string) string { return "/assets/" + name + "?v=" + assets },
			"iso":   func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
			"utc":   func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
			"state": func(s store.State) string {
				r := []rune(text.New(string(s)).In(lang))
				return strings.ToUpper(string(r[0])) + string(r[1:])
			},
			// Only for what target.Preview returns.
			"safe":    func(s string) template.HTML { return template.HTML(s) },
			"minutes": func(d time.Duration) int { return int(d.Minutes()) },
			"icon":    icon,
			"logo":    logo,
			"dict":    func(k string, v any) map[string]any { return map[string]any{k: v} },
		}
		for _, page := range pages {
			out[lang][page] = template.Must(template.New("layout.html").Funcs(funcs).
				ParseFS(files, "templates/layout.html", "templates/parts.html", "templates/"+page+".html"))
		}
	}
	return out
}

func (p *panel) render(r *request, status int, page, section string, data any) error {
	return p.renderPart(r, status, page, "layout.html", section, data)
}

func (p *panel) renderPart(r *request, status int, page, part, section string, data any) error {
	v := view{Lang: r.lang, Section: section, Year: time.Now().Year(), Version: p.version, Data: data}
	if section != "" {
		var err error
		if v.Paused, err = queue.Paused(r.ctx, p.Store); err != nil {
			return err
		}
		problems, err := p.problems(r)
		if err != nil {
			return err
		}
		v.Problems = len(problems)
		if part == "layout.html" {
			v.Flash = p.takeFlash(r)
		}
	}
	var out bytes.Buffer
	if err := p.templates[r.lang][page].ExecuteTemplate(&out, part, v); err != nil {
		return err
	}
	r.w.Header().Set("Content-Type", "text/html; charset=utf-8")
	r.w.WriteHeader(status)
	_, err := out.WriteTo(r.w)
	if err != nil {
		return nil // the browser left
	}
	return nil
}

// problems are the deliveries that need a person.
func (p *panel) problems(r *request) ([]store.Delivery, error) {
	doubtful, err := p.Store.DeliveriesIn(r.ctx, store.Doubtful)
	if err != nil {
		return nil, err
	}
	failed, err := p.Store.DeliveriesIn(r.ctx, store.Failed)
	return append(doubtful, failed...), err
}

// Drawn on a 24 grid with 2 px strokes. They decorate: the words are always beside them.
var icons = map[string]string{
	"home":        "M3 3h8v8H3zM13 3h8v5h-8zM13 10h8v11h-8zM3 13h8v8H3z",
	"recipes":     "M13 2L4 14h7l-1 8 9-12h-7z",
	"connections": "M9 2v6M15 2v6M6 8h12v4a6 6 0 0 1-12 0zM12 18v4",
	"history":     "M8 6h13M8 12h13M8 18h13M3 6h2M3 12h2M3 18h2",
	"out":         "M10 3H4v18h6M9 12h12M17 8l4 4-4 4",
}

func icon(name string) template.HTML {
	return template.HTML(`<svg class="icon" viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><path d="` + icons[name] + `"/></svg>`)
}
