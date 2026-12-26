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

// ---------- home ----------

func (p *panel) home(r *request) error {
	var d struct {
		Pending, Problems, Sent         []store.Delivery
		Notices                         []store.Notice
		HasSource, HasTarget, HasRecipe bool
		PausedRecipes                   []store.Recipe
	}
	connections, err := p.Store.Connections(r.ctx)
	if err != nil {
		return err
	}
	for _, c := range connections {
		d.HasSource = d.HasSource || service.IsSource(c)
		d.HasTarget = d.HasTarget || !service.IsSource(c)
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
}

type recipePage struct {
	Recipe  *store.Recipe // nil for a new one
	Form    service.RecipeForm
	Sources []store.Connection
	Targets []recipeTarget
	Pending int
	Error   string
	Preview previewPart
}

type previewPart struct {
	Item  *source.Item
	List  []service.Preview
	Error string
	Skips bool // the filter leaves the latest item out
	Empty bool // there is nothing yet, so the item is invented
}

func (p *panel) showRecipe(r *request, status int, rec *store.Recipe, f service.RecipeForm, problem string) error {
	d := recipePage{Recipe: rec, Form: f, Error: problem}
	sources, targets, err := p.ends(r)
	if err != nil {
		return err
	}
	if len(sources) == 0 || len(targets) == 0 {
		return p.back(r, "/connections", text.New("A recipe needs a source and a target. Connect them first."), nil)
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
		if t.Template == "" {
			t.Template = string(tgt.DefaultTemplate())
		}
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
	f := service.RecipeForm{Delay: service.DefaultDelay}
	if _, targets, err := p.ends(r); err != nil {
		return err
	} else if len(targets) == 1 {
		f.To = []string{targets[0].Name}
	}
	return p.showRecipe(r, http.StatusOK, nil, f, "")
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
	return p.showRecipe(r, http.StatusOK, &rec, service.FormOf(rec), "")
}

// form reads a recipe from the request.
func (r *request) form() (service.RecipeForm, error) {
	if err := r.ParseForm(); err != nil {
		return service.RecipeForm{}, text.Errorf("the form is too large or is not valid")
	}
	f := service.RecipeForm{Name: r.PostFormValue("name"), From: r.PostFormValue("from"), To: r.PostForm["to"], Templates: map[string]string{},
		Tags: r.PostFormValue("tags"), ExcludeTags: r.PostFormValue("exclude_tags"), Authors: r.PostFormValue("authors"),
		DryRun: r.PostFormValue("mode") != "live"}
	for key, v := range r.PostForm {
		if len(key) > 9 && key[:9] == "template:" {
			f.Templates[key[9:]] = v[0]
		}
	}
	minutes, err := strconv.Atoi(r.PostFormValue("delay"))
	if err != nil || minutes < 0 || minutes > int(service.MaxDelay.Minutes()) {
		return f, text.Errorf("the margin must be between 0 and 24 hours")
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
	if err == nil {
		if rec == nil {
			_, err = p.CreateRecipe(r.ctx, f)
		} else {
			err = p.UpdateRecipe(r.ctx, rec.ID, f)
		}
	}
	if err != nil {
		return p.showRecipe(r, http.StatusUnprocessableEntity, rec, f, text.ErrorIn(r.lang, err))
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
		pending := map[string]service.Pending{"send": service.SendPending, "discard": service.DiscardPending}[r.PostFormValue("pending")]
		return p.back(r, page, text.New("The recipe works again."), p.ResumeRecipe(r.ctx, rec, pending))
	case "remove":
		return p.back(r, "/recipes", text.New("The recipe %s was removed.", rec.Name), p.Store.RemoveRecipe(r.ctx, rec.ID))
	case "deliver":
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
	HookURL string
	Hint    string
	Alerts  bool
}

type connectionsPage struct {
	List  []connectionRow
	Chats []connectionRow // where the notices can go
}

func (p *panel) connections(r *request) error {
	list, err := p.Store.Connections(r.ctx)
	if err != nil {
		return err
	}
	alerts, _ := queue.Alerts(r.ctx, p.Store) // none is fine
	var d connectionsPage
	for _, c := range list {
		kind, err := service.KindOf(c.Kind)
		if err != nil {
			return err
		}
		row := connectionRow{c, kind.Name, kind.Source, kind.Generated, p.HookURL(c), p.Hint(r.ctx, c), c.ID == alerts.ID}
		d.List = append(d.List, row)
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
	return p.render(r, http.StatusOK, "connect", "connections", groups)
}

type connectionPage struct {
	Kind     service.Kind
	Name     string
	Address  string
	Existing *store.Connection // to replace its credential
	Error    string
}

func (p *panel) connectionNew(r *request) error {
	kind, err := service.KindOf(r.PathValue("kind"))
	if err != nil {
		return errNotFound
	}
	return p.render(r, http.StatusOK, "connection", "connections", connectionPage{Kind: kind})
}

func (p *panel) connectionAdd(r *request) error {
	kind, err := service.KindOf(r.PathValue("kind"))
	if err != nil {
		return errNotFound
	}
	d := connectionPage{Kind: kind, Name: r.PostFormValue("name"), Address: r.PostFormValue("address")}
	secret := r.secret(kind)
	c, err := p.NewConnection(r.ctx, kind.ID, d.Name, d.Address)
	var found text.Message
	if err == nil {
		found, err = p.AddConnection(r.ctx, c, secret)
	}
	if err != nil {
		// The credential never goes back to the page.
		d.Error = text.ErrorIn(r.lang, err)
		return p.render(r, http.StatusUnprocessableEntity, "connection", "connections", d)
	}
	if kind.Generated {
		return p.showSecret(r, kind, c, secret)
	}
	return p.back(r, "/connections", text.New("Saved. It works: %s", found), nil)
}

// secret is the credential of the form, or a new one when CrossBits makes it.
func (r *request) secret(kind service.Kind) vault.Secret {
	if kind.Generated {
		return service.NewSecret()
	}
	return vault.NewSecret(strings.TrimSpace(r.PostFormValue("secret")))
}

// showSecret is the only page with a credential, right after CrossBits makes it. It is the answer to the form
// and not a page of its own, so it cannot be visited again.
func (p *panel) showSecret(r *request, kind service.Kind, c store.Connection, secret vault.Secret) error {
	return p.render(r, http.StatusOK, "secret", "connections", map[string]any{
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

func (p *panel) connectionSecret(r *request) error {
	c, err := p.connectionByID(r)
	if err != nil {
		return err
	}
	kind, err := service.KindOf(c.Kind)
	if err != nil {
		return err
	}
	return p.render(r, http.StatusOK, "connection", "connections", connectionPage{Kind: kind, Existing: &c})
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
	secret := r.secret(kind)
	found, err := p.ReplaceSecret(r.ctx, c, secret)
	if err != nil {
		return p.render(r, http.StatusUnprocessableEntity, "connection", "connections",
			connectionPage{Kind: kind, Existing: &c, Error: text.ErrorIn(r.lang, err)})
	}
	if kind.Generated {
		return p.showSecret(r, kind, c, secret)
	}
	return p.back(r, "/connections", text.New("Saved. It works: %s", found), nil)
}

func (p *panel) connectionDo(r *request) error {
	c, err := p.connectionByID(r)
	if err != nil {
		return err
	}
	switch r.PathValue("do") {
	case "check":
		found, err := p.CheckConnection(r.ctx, c)
		return p.back(r, "/connections", text.New("It works: %s", found), err)
	case "remove":
		done := text.New("%s was removed. Its credential is still valid: revoke it where you made it.", c.Name)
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
