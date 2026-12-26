package panel

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const historyPage = 50

func (r *request) id() (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, errNotFound
	}
	return id, nil
}

// ---------- the first steps ----------

// setup is how far somebody has got before the first recipe.
type setup struct {
	Source, Target string // the first one of each, empty when there is none
	HasRecipe      bool
}

func (p *panel) setup(r *request) (s setup, err error) {
	sources, targets, err := p.ends(r)
	if err != nil {
		return s, err
	}
	if len(sources) > 0 {
		s.Source = sources[0].Name
	}
	if len(targets) > 0 {
		s.Target = targets[0].Name
	}
	recipes, err := p.Store.Recipes(r.ctx)
	s.HasRecipe = len(recipes) > 0
	return s, err
}

// Next is the page of the step that is missing.
func (s setup) Next() string {
	switch {
	case s.Source == "":
		return "/connect?of=source"
	case s.Target == "":
		return "/connect?of=target"
	}
	return "/recipes/new"
}

// after is where somebody goes once a connection is saved: to the next step of the first recipe, or back to
// the list with the offer of using it.
func (p *panel) after(r *request, c store.Connection) (to string, next flash, err error) {
	s, err := p.setup(r)
	if err != nil {
		return "", next, err
	}
	q := "/recipes/new?to="
	if service.IsSource(c) {
		q = "/recipes/new?from="
	}
	if !s.HasRecipe {
		return s.Next(), next, nil
	}
	return "/connections", flash{Link: q + c.Name, Do: text.New("Use it in a recipe")}, nil
}

// ---------- questions ----------

// question is what an action asks before it is done.
type question struct {
	Text, Yes text.Message
	Danger    bool
	Back      string // where "no" goes
}

// confirmed tells whether somebody already said yes. If not, it asks. With JavaScript the question was in a
// dialog and this page is never seen, and without it nothing is done by a single click.
func (p *panel) confirmed(r *request, section string, q question) (bool, error) {
	if r.PostFormValue("confirmed") == "yes" {
		return true, nil
	}
	return false, p.render(r, http.StatusOK, "confirm", section, map[string]any{
		"Question": q.Text, "Yes": q.Yes, "Danger": q.Danger, "Back": q.Back, "Action": r.URL.Path, "Fields": r.PostForm,
	})
}

// ---------- home ----------

func (p *panel) home(r *request) error {
	var d struct {
		Pending, Problems, Sent []store.Delivery
		Notices                 []store.Notice
		HasRecipe               bool
		PausedRecipes           []store.Recipe
	}
	recipes, err := p.Store.Recipes(r.ctx)
	if err != nil {
		return err
	}
	d.HasRecipe = len(recipes) > 0
	for _, x := range recipes {
		if x.Paused {
			d.PausedRecipes = append(d.PausedRecipes, x)
		}
	}
	if d.Pending, err = p.Store.DeliveriesIn(r.ctx, store.Pending); err != nil {
		return err
	}
	if d.Problems, err = p.problems(r); err != nil {
		return err
	}
	if d.Sent, err = p.Store.Deliveries(r.ctx, store.Sent, 0, 5); err != nil {
		return err
	}
	if d.Notices, err = p.Store.Notices(r.ctx, 8); err != nil {
		return err
	}
	return p.render(r, http.StatusOK, "home", "home", d)
}

func (p *panel) pause(r *request) error {
	return p.back(r, "/", text.New("Everything is paused. Nothing goes out until you resume it."), queue.SetPaused(r.ctx, p.Store, true))
}

func (p *panel) resume(r *request) error {
	return p.back(r, "/", text.New("CrossBits publishes again."), queue.SetPaused(r.ctx, p.Store, false))
}

// ---------- history ----------

var states = []store.State{store.Pending, store.Sent, store.DryRun, store.Doubtful, store.Failed, store.Cancelled, store.Expired}

func (p *panel) history(r *request) error {
	state := store.State(r.FormValue("state"))
	if state != "" && !slices.Contains(states, state) {
		return errNotFound
	}
	before, _ := strconv.ParseInt(r.FormValue("before"), 10, 64)
	list, err := p.Store.Deliveries(r.ctx, state, before, historyPage+1)
	if err != nil {
		return err
	}
	next := int64(0)
	if len(list) > historyPage {
		list = list[:historyPage]
		next = list[historyPage-1].ID
	}
	return p.render(r, http.StatusOK, "history", "history", map[string]any{
		"List": list, "State": state, "States": states, "Next": next, "First": before <= 0,
	})
}

func (p *panel) delivery(r *request) error {
	id, err := r.id()
	if err != nil {
		return err
	}
	d, err := p.Store.Delivery(r.ctx, id)
	if err != nil {
		return err
	}
	to := "/"
	if r.PostFormValue("from") == "history" {
		to = "/history"
	}
	switch r.PathValue("do") {
	case "cancel":
		return p.back(r, to, text.New("Cancelled: %q does not go to %s.", d.Title, d.TargetName), p.Cancel(r.ctx, id))
	case "retry":
		q := question{Text: text.New("%q goes to %s now, without a margin.", d.Title, d.TargetName), Yes: text.New("Publish"), Back: to}
		if d.State == store.Doubtful {
			q.Text, q.Yes = text.New("Have you looked in %s and is it not there? It is going to be published again.", d.TargetName), text.New("Publish again")
		}
		// A failed one is known not to be there. A doubtful one without the answer is refused below.
		if d.State != store.Failed && (d.State != store.Doubtful || r.PostFormValue("not_published") == "yes") {
			if yes, err := p.confirmed(r, "history", q); !yes {
				return err
			}
		}
		err := p.Retry(r.ctx, d, r.PostFormValue("not_published") == "yes")
		return p.back(r, to, text.New("%q goes to %s now.", d.Title, d.TargetName), err)
	case "sent":
		return p.back(r, to, text.New("Saved as published."), p.MarkSent(r.ctx, id))
	case "dismiss":
		return p.back(r, to, text.New("Dismissed."), p.Dismiss(r.ctx, id))
	}
	return errNotFound
}

// ---------- recipes ----------

// problem is an error as a form shows it, with its field.
func (r *request) problem(err error) (message, field string) {
	if err == nil {
		return "", ""
	}
	var f *service.FieldError
	if errors.As(err, &f) {
		field = f.Field
	}
	return text.ErrorIn(r.lang, err), field
}

func (p *panel) recipes(r *request) error {
	recipes, err := p.Store.Recipes(r.ctx)
	if err != nil {
		return err
	}
	sources, targets, err := p.ends(r)
	if err != nil {
		return err
	}
	return p.render(r, http.StatusOK, "recipes", "recipes", map[string]any{
		"List": recipes, "Ready": len(sources) > 0 && len(targets) > 0,
	})
}

func (p *panel) ends(r *request) (sources, targets []store.Connection, err error) {
	connections, err := p.Store.Connections(r.ctx)
	for _, c := range connections {
		if service.IsSource(c) {
			sources = append(sources, c)
		} else {
			targets = append(targets, c)
		}
	}
	return sources, targets, err
}

// recipeTarget is a target in the form of a recipe.
type recipeTarget struct {
	Name     string
	Kind     string
	Address  string
	Chosen   bool
	Template string
	Custom   bool // the text is not the usual one of its network
}

type recipePage struct {
	Recipe  *store.Recipe // nil for a new one
	Form    service.RecipeForm
	Sources []store.Connection
	Targets []recipeTarget
	Pending int
	Error   string
	Field   string // where the error is, if it is in one
	Preview previewPart
}

type previewPart struct {
	Item  *source.Item
	List  []service.Preview
	Error string
	Skips bool // the filter leaves the latest item out
	Empty bool // there is nothing yet, so the item is invented
}

func (p *panel) showRecipe(r *request, status int, rec *store.Recipe, f service.RecipeForm, problem error) error {
	d := recipePage{Recipe: rec, Form: f}
	d.Error, d.Field = r.problem(problem)
	sources, targets, err := p.ends(r)
	if err != nil {
		return err
	}
	if len(sources) == 0 || len(targets) == 0 {
		s, err := p.setup(r)
		return p.back(r, s.Next(), text.New("A recipe needs a source and a target. Connect them first."), err)
	}
	d.Sources = sources
	if d.Form.From == "" {
		d.Form.From = sources[0].Name
	}
	for _, c := range targets {
		tgt, err := p.Target(c)
		if err != nil {
			return err
		}
		t := recipeTarget{Name: c.Name, Kind: c.Kind, Address: c.Address, Chosen: slices.Contains(f.To, c.Name), Template: f.Templates[c.Name]}
		usual := string(tgt.DefaultTemplate())
		if t.Template == "" {
			t.Template = usual
		}
		t.Custom = strings.TrimSpace(strings.ReplaceAll(t.Template, "\r\n", "\n")) != usual || d.Field == "template:"+c.Name
		d.Targets = append(d.Targets, t)
	}
	if rec != nil {
		if d.Pending, err = p.Store.CountPending(r.ctx, rec.ID); err != nil {
			return err
		}
	}
	d.Preview = p.previewOf(r, d.Form)
	return p.render(r, status, "recipe", "recipes", d)
}

func (p *panel) recipeNew(r *request) error {
	f := service.RecipeForm{Delay: service.DefaultDelay, From: r.FormValue("from")}
	if to := r.FormValue("to"); to != "" {
		f.To = []string{to}
	} else if _, targets, err := p.ends(r); err != nil {
		return err
	} else if len(targets) == 1 {
		f.To = []string{targets[0].Name}
	}
	return p.showRecipe(r, http.StatusOK, nil, f, nil)
}

func (p *panel) recipeByID(r *request) (store.Recipe, error) {
	id, err := r.id()
	if err != nil {
		return store.Recipe{}, err
	}
	return p.Store.RecipeByID(r.ctx, id)
}

func (p *panel) recipeEdit(r *request) error {
	rec, err := p.recipeByID(r)
	if err != nil {
		return err
	}
	return p.showRecipe(r, http.StatusOK, &rec, service.FormOf(rec), nil)
}

// form reads a recipe from the request.
func (r *request) form() (service.RecipeForm, error) {
	if err := r.ParseForm(); err != nil {
		return service.RecipeForm{}, text.Errorf("the form is too large or is not valid")
	}
	f := service.RecipeForm{Name: service.Slug(r.PostFormValue("name")), From: r.PostFormValue("from"), To: r.PostForm["to"], Templates: map[string]string{},
		Tags: r.PostFormValue("tags"), ExcludeTags: r.PostFormValue("exclude_tags"), Authors: r.PostFormValue("authors"),
		DryRun: r.PostFormValue("mode") != "live"}
	for key, v := range r.PostForm {
		if len(key) > 9 && key[:9] == "template:" {
			f.Templates[key[9:]] = v[0]
		}
	}
	minutes, err := strconv.Atoi(r.PostFormValue("delay"))
	if err != nil || minutes < 0 || minutes > int(service.MaxDelay.Minutes()) {
		return f, &service.FieldError{Field: "delay", Err: text.Errorf("the margin must be between 0 and 24 hours")}
	}
	f.Delay = time.Duration(minutes) * time.Minute
	return f, nil
}

func (p *panel) recipeSave(r *request) error {
	var rec *store.Recipe
	if r.PathValue("id") != "" {
		old, err := p.recipeByID(r)
		if err != nil {
			return err
		}
		rec = &old
	}
	f, err := r.form()
	if rec != nil {
		f.From = rec.SourceName // it does not change: another source is another recipe
	}
	if err == nil && f.Name == "" {
		if rec != nil {
			f.Name = rec.Name
		} else if f.Name, err = p.RecipeName(r.ctx, f); err != nil {
			return err
		}
	}
	if err == nil {
		if rec == nil {
			_, err = p.CreateRecipe(r.ctx, f)
		} else {
			err = p.UpdateRecipe(r.ctx, rec.ID, f)
		}
	}
	if err != nil {
		return p.showRecipe(r, http.StatusUnprocessableEntity, rec, f, err)
	}
	done := text.New("Saved. What is new from now on goes out by itself.")
	if f.DryRun {
		done = text.New("Saved in dry run: nothing is published.")
	}
	return p.back(r, "/recipes", done, nil)
}

func (p *panel) recipeDo(r *request) error {
	rec, err := p.recipeByID(r)
	if err != nil {
		return err
	}
	page := "/recipes/" + r.PathValue("id")
	switch r.PathValue("do") {
	case "pause":
		_, err := p.Store.Pause(r.ctx, rec.ID, text.New("by hand"))
		return p.back(r, page, text.New("The recipe is paused."), err)
	case "resume":
		if r.PostFormValue("pending") == "discard" {
			q := question{Text: text.New("What waits in this recipe is cancelled. You can publish it later from the history."), Yes: text.New("Resume and discard them"), Danger: true, Back: page}
			if yes, err := p.confirmed(r, "recipes", q); !yes {
				return err
			}
		}
		pending := map[string]service.Pending{"send": service.SendPending, "discard": service.DiscardPending}[r.PostFormValue("pending")]
		return p.back(r, page, text.New("The recipe works again."), p.ResumeRecipe(r.ctx, rec, pending))
	case "remove":
		q := question{Text: text.New("Remove the recipe %s? What waits is cancelled. The history stays.", rec.Name), Yes: text.New("Remove"), Danger: true, Back: page}
		if yes, err := p.confirmed(r, "recipes", q); !yes {
			return err
		}
		return p.back(r, "/recipes", text.New("The recipe %s was removed.", rec.Name), p.Store.RemoveRecipe(r.ctx, rec.ID))
	case "deliver":
		q := question{Text: text.New("The latest item goes to the targets of this recipe after its margin."), Yes: text.New("Publish"), Back: page}
		if yes, err := p.confirmed(r, "recipes", q); !yes {
			return err
		}
		src, err := p.SourceOf(r.ctx, rec)
		if err != nil {
			return p.back(r, page, text.Message{}, err)
		}
		item, err := src.Latest(r.ctx)
		if err != nil {
			return p.back(r, page, text.Message{}, err)
		}
		made, err := p.Deliver(r.ctx, rec, item, false)
		done := text.New("%q is waiting in the summary. It goes out after the margin.", item.Title)
		if err == nil && len(made) == 0 {
			done = text.New("%q already had its delivery, so it is not repeated.", item.Title)
		}
		return p.back(r, "/", done, err)
	}
	return errNotFound
}

// ---------- preview ----------

// previewOf shows the latest item as the form would publish it. A form that is not finished is normal here.
func (p *panel) previewOf(r *request, f service.RecipeForm) (out previewPart) {
	if len(f.To) == 0 {
		out.Error = text.New("Choose a target to see how it looks.").In(r.lang)
		return out
	}
	if f.Name == "" {
		f.Name = "preview"
	}
	rec, err := p.Recipe(r.ctx, f)
	if err != nil {
		out.Error = text.ErrorIn(r.lang, err)
		return out
	}
	item, err := p.latestItem(r, rec)
	if errors.Is(err, source.ErrEmpty) {
		out.Empty, err = true, nil
		item = source.Item{Title: text.New("The title of something new").In(r.lang), URL: "https://example.com/", Excerpt: text.New("And its summary.").In(r.lang)}
	}
	if err != nil {
		out.Error = text.ErrorIn(r.lang, err)
		return out
	}
	out.Item, out.Skips = &item, !out.Empty && !rec.Filter.Match(item)
	if out.List, err = p.Preview(r.ctx, rec, item); err != nil {
		out.Error = text.ErrorIn(r.lang, err)
	}
	return out
}

// latestItem asks the source at most once a minute, however fast somebody writes.
func (p *panel) latestItem(r *request, rec store.Recipe) (source.Item, error) {
	p.mu.Lock()
	c, ok := p.latest[rec.SourceID]
	p.mu.Unlock()
	if ok && time.Since(c.at) < time.Minute {
		return c.item, nil
	}
	src, err := p.SourceOf(r.ctx, rec)
	if err != nil {
		return source.Item{}, err
	}
	item, err := src.Latest(r.ctx)
	if err == nil {
		p.mu.Lock()
		p.latest[rec.SourceID] = cachedItem{item, time.Now()}
		p.mu.Unlock()
	}
	return item, err
}

func (p *panel) preview(r *request) error {
	f, err := r.form()
	d := previewPart{}
	if err != nil {
		d.Error = text.ErrorIn(r.lang, err)
	} else {
		d = p.previewOf(r, f)
	}
	return p.renderPart(r, http.StatusOK, "recipe", "preview", "", d)
}

// ---------- connections ----------

type connectionRow struct {
	store.Connection
	Service string
	Source  bool
	Made    bool // its credential is generated
	Renews  bool
	HookURL string
	Hint    string
	Alerts  bool
	Recipes []store.Recipe // the ones that use it
}

func (c connectionRow) Expired() bool { return time.Now().After(c.ExpiresAt) }

type connectionsPage struct {
	Groups []connectionGroup
	Chats  []connectionRow // where the notices can go
}

type connectionGroup struct {
	Title text.Message
	Of    string
	List  []connectionRow
}

// usedBy are the recipes that a connection cannot leave.
func usedBy(c store.Connection, recipes []store.Recipe) (out []store.Recipe) {
	for _, x := range recipes {
		if x.SourceID == c.ID || slices.ContainsFunc(x.Targets, func(t store.RecipeTarget) bool { return t.ID == c.ID }) {
			out = append(out, x)
		}
	}
	return out
}

func (p *panel) connections(r *request) error {
	list, err := p.Store.Connections(r.ctx)
	if err != nil {
		return err
	}
	alerts, _ := queue.Alerts(r.ctx, p.Store) // none is fine
	recipes, err := p.Store.Recipes(r.ctx)
	if err != nil {
		return err
	}
	d := connectionsPage{Groups: []connectionGroup{{Title: text.New("Sources"), Of: "source"}, {Title: text.New("Targets"), Of: "target"}}}
	for _, c := range list {
		kind, err := service.KindOf(c.Kind)
		if err != nil {
			return err
		}
		row := connectionRow{c, kind.Name, kind.Source, kind.Generated, kind.Renews, p.HookURL(c), p.Hint(r.ctx, c), c.ID == alerts.ID, usedBy(c, recipes)}
		g := &d.Groups[1]
		if row.Source {
			g = &d.Groups[0]
		}
		g.List = append(g.List, row)
		if service.CanAlert(c) {
			d.Chats = append(d.Chats, row)
		}
	}
	return p.render(r, http.StatusOK, "connections", "connections", d)
}

type kindGroup struct {
	Title text.Message
	Hint  text.Message
	Kinds []service.Kind
}

func (p *panel) connect(r *request) error {
	groups := []kindGroup{
		{Title: text.New("Sources"), Hint: text.New("Where the new posts come from.")},
		{Title: text.New("Targets"), Hint: text.New("Where they are published.")},
	}
	for _, k := range service.Kinds {
		g := &groups[1]
		if k.Source {
			g = &groups[0]
		}
		g.Kinds = append(g.Kinds, k)
	}
	switch r.FormValue("of") { // one step at a time
	case "source":
		groups = groups[:1]
	case "target":
		groups = groups[1:]
	}
	return p.render(r, http.StatusOK, "connect", "connections", groups)
}

type connectionPage struct {
	Kind     service.Kind
	Name     string
	Address  string
	Existing *connectionRow // when it is saved already
	Off      bool           // incoming webhooks are off, so this one would receive nothing
	Error    string
	Field    string // where the error is, if it is in one
}

func (p *panel) connectionNew(r *request) error {
	kind, err := service.KindOf(r.PathValue("kind"))
	if err != nil {
		return errNotFound
	}
	return p.render(r, http.StatusOK, "connection", "connections", connectionPage{Kind: kind, Off: kind.ID == service.WebhookIn && p.HooksURL == ""})
}

func (p *panel) connectionAdd(r *request) error {
	kind, err := service.KindOf(r.PathValue("kind"))
	if err != nil {
		return errNotFound
	}
	d := connectionPage{Kind: kind, Name: service.Slug(r.PostFormValue("name")), Address: r.PostFormValue("address")}
	secret := r.secret(kind)
	c, err := p.NewConnection(r.ctx, kind.ID, d.Name, d.Address)
	var found text.Message
	if err == nil {
		found, err = p.AddConnection(r.ctx, c, secret)
	}
	if err != nil {
		// The credential never goes back to the page.
		d.Error, d.Field = r.problem(err)
		return p.render(r, http.StatusUnprocessableEntity, "connection", "connections", d)
	}
	if kind.Generated {
		return p.showSecret(r, kind, c, secret)
	}
	to, f, err := p.after(r, c)
	f.Message = text.New("%s is saved. It works: %s", c.Name, found)
	return p.backWith(r, to, f, err)
}

// secret is the credential of the form, or a new one when CrossBits makes it.
func (r *request) secret(kind service.Kind) vault.Secret {
	if kind.Generated {
		return service.NewSecret()
	}
	// Threads and Facebook may need two. They go together, as the command takes them.
	return vault.NewSecret(strings.TrimSpace(r.PostFormValue("secret") + " " + r.PostFormValue("app_secret")))
}

// showSecret is the only page with a credential, right after CrossBits makes it. It is the answer to the form
// and not a page of its own, so it cannot be visited again.
func (p *panel) showSecret(r *request, kind service.Kind, c store.Connection, secret vault.Secret) error {
	next, _, err := p.after(r, c)
	if err != nil {
		return err
	}
	return p.render(r, http.StatusOK, "secret", "connections", map[string]any{
		"Next": next,
		"Name": c.Name, "Address": c.Address, "Source": kind.Source, "URL": p.HookURL(c), "Secret": secret.Reveal(),
	})
}

func (p *panel) connectionByID(r *request) (store.Connection, error) {
	id, err := r.id()
	if err != nil {
		return store.Connection{}, err
	}
	return p.Store.ConnectionByID(r.ctx, id)
}

// edit shows a saved connection, with the problem of the last try if there was one.
func (p *panel) edit(r *request, c store.Connection, name string, problem error) error {
	kind, err := service.KindOf(c.Kind)
	if err != nil {
		return err
	}
	recipes, err := p.Store.Recipes(r.ctx)
	if err != nil {
		return err
	}
	d := connectionPage{Kind: kind, Name: name, Existing: &connectionRow{Connection: c, Service: kind.Name, Source: kind.Source, HookURL: p.HookURL(c), Recipes: usedBy(c, recipes)}}
	status := http.StatusOK
	if problem != nil {
		status = http.StatusUnprocessableEntity
		d.Error, d.Field = r.problem(problem)
	}
	return p.render(r, status, "edit", "connections", d)
}

func (p *panel) connectionEdit(r *request) error {
	c, err := p.connectionByID(r)
	if err != nil {
		return err
	}
	return p.edit(r, c, c.Name, nil)
}

func (p *panel) connectionRename(r *request) error {
	c, err := p.connectionByID(r)
	if err != nil {
		return err
	}
	name := service.Slug(r.PostFormValue("name"))
	err = p.Rename(r.ctx, c, name)
	var f *service.FieldError
	if errors.As(err, &f) {
		return p.edit(r, c, name, err)
	}
	return p.back(r, "/connections", text.New("Now it is called %s.", name), err)
}

func (p *panel) connectionReplace(r *request) error {
	c, err := p.connectionByID(r)
	if err != nil {
		return err
	}
	kind, err := service.KindOf(c.Kind)
	if err != nil {
		return err
	}
	if kind.Generated {
		q := question{Text: text.New("The old secret stops working at once."), Yes: text.New("Make a new secret"), Danger: true, Back: "/connections/" + r.PathValue("id")}
		if yes, err := p.confirmed(r, "connections", q); !yes {
			return err
		}
	}
	secret := r.secret(kind)
	found, err := p.ReplaceSecret(r.ctx, c, secret)
	if err != nil {
		return p.edit(r, c, c.Name, &service.FieldError{Field: "secret", Err: err})
	}
	if kind.Generated {
		return p.showSecret(r, kind, c, secret)
	}
	return p.back(r, "/connections", text.New("%s is saved. It works: %s", c.Name, found), nil)
}

func (p *panel) connectionDo(r *request) error {
	c, err := p.connectionByID(r)
	if err != nil {
		return err
	}
	switch r.PathValue("do") {
	case "check":
		found, err := p.CheckConnection(r.ctx, c)
		return p.back(r, "/connections", text.New("%s works: %s", c.Name, found), err)
	case "remove":
		q := question{Text: text.New("Remove %s?", c.Name), Yes: text.New("Remove"), Danger: true, Back: "/connections/" + r.PathValue("id")}
		done := text.New("%s was removed.", c.Name)
		k, err := service.KindOf(c.Kind)
		if err == nil && k.Secret != "" {
			q.Text = text.New("Remove %s and its credential?", c.Name)
			done = text.New("%s was removed. Its credential is still valid: revoke it where you made it.", c.Name)
		}
		if yes, err := p.confirmed(r, "connections", q); !yes {
			return err
		}
		return p.back(r, "/connections", done, p.Store.RemoveConnection(r.ctx, c.ID))
	}
	return errNotFound
}

func (p *panel) alerts(r *request) error {
	name := r.PostFormValue("target")
	if name == "" {
		return p.back(r, "/connections", text.New("The notices stay in the panel."), queue.SetAlerts(r.ctx, p.Store, nil))
	}
	c, err := p.Connection(r.ctx, name)
	if err == nil && !service.CanAlert(c) {
		err = text.Errorf("the notices can only go to a Telegram chat")
	}
	if err == nil {
		err = queue.SetAlerts(r.ctx, p.Store, &c)
	}
	return p.back(r, "/connections", text.New("New notices go to %s too.", c.Name), err)
}
