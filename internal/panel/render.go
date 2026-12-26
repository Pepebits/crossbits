package panel

import (
	"bytes"
	"encoding/json"
	"html/template"
	"net/http"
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
	Setup    *setup // until there is a recipe
	Problem  bool   // the form came back with an error
	Paused   bool
	Problems int
	Year     int
	Version  string
	Data     any
}

var pages = []string{"login", "error", "home", "history", "recipes", "recipe", "connections", "connection", "connect", "edit", "secret", "confirm"}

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
			"example": example,
			"logo":    logo,
			"dict": func(pairs ...any) map[string]any {
				m := map[string]any{}
				for i := 0; i+1 < len(pairs); i += 2 {
					m[pairs[i].(string)] = pairs[i+1]
				}
				return m
			},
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
	v := view{Lang: r.lang, Section: section, Year: time.Now().Year(), Version: p.version, Problem: status == http.StatusUnprocessableEntity, Data: data}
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
			s, err := p.setup(r)
			if err != nil {
				return err
			}
			if !s.HasRecipe {
				v.Setup = &s
			}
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
	"away":        "M14 4h6v6M20 4l-9 9M9 5H4v15h15v-5",
	"bad":         "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M12 7v6M12 16v1",
	"good":        "M4 12l5 6L20 6",
}

func icon(name string) template.HTML {
	return template.HTML(`<svg class="icon" viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><path d="` + icons[name] + `"/></svg>`)
}

// example is a request that another program can send, ready to paste in a terminal.
func example(url, secret, site, title, path string) string {
	body, _ := json.Marshal(map[string]string{"title": title, "url": site + "/" + path})
	quoted := strings.ReplaceAll(string(body), "'", `'\''`)
	return "curl " + url + " \\\n  -H 'Authorization: Bearer " + secret + "' \\\n  -H 'Content-Type: application/json' \\\n  -d '" + quoted + "'"
}
