package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
)

const (
	defaultDelay = 10 * time.Minute
	maxDelay     = 24 * time.Hour
)

func (a *app) findRecipe(ctx context.Context, name string) (store.Recipe, error) {
	r, err := a.store.Recipe(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return r, fmt.Errorf("there is no recipe called %q", name)
	}
	return r, err
}

func (a *app) recipe(ctx context.Context, args []string) error {
	if len(args) == 1 && args[0] == "list" {
		return a.recipeList(ctx)
	}
	if len(args) < 2 {
		return errUsage
	}
	if args[0] == "add" {
		return a.recipeAdd(ctx, args[1:])
	}
	r, err := a.findRecipe(ctx, args[1])
	if err != nil {
		return err
	}
	switch rest := args[2:]; {
	case args[0] == "set":
		return a.recipeSet(ctx, r, rest)
	case args[0] == "resume":
		return a.recipeResume(ctx, r, rest)
	case len(rest) > 0:
		return errUsage
	case args[0] == "pause":
		_, err := a.store.Pause(ctx, r.ID, "by hand")
		return err
	case args[0] == "remove":
		return a.store.RemoveRecipe(ctx, r.ID)
	}
	return errUsage
}

func (a *app) recipeAdd(ctx context.Context, args []string) error {
	var from, to, template, tags, exclude, authors string
	r := store.Recipe{Since: time.Now()}
	pos, err := flags(args, 1, func(fs *flag.FlagSet) {
		fs.StringVar(&from, "from", "", "")
		fs.StringVar(&to, "to", "", "")
		fs.StringVar(&template, "template", "", "")
		fs.StringVar(&tags, "tag", "", "")
		fs.StringVar(&exclude, "exclude-tag", "", "")
		fs.StringVar(&authors, "author", "", "")
		fs.DurationVar(&r.Delay, "delay", defaultDelay, "")
		fs.BoolVar(&r.DryRun, "dry-run", false, "")
	})
	if err != nil {
		return err
	}
	r.Name = pos[0]
	if err := errors.Join(checkName(r.Name), checkDelay(r.Delay)); err != nil {
		return err
	}
	if from == "" || to == "" {
		return errors.New("a recipe needs --from <source> and --to <target>")
	}
	src, err := a.find(ctx, from)
	if err != nil {
		return err
	}
	if src.Kind != kindGhost {
		return fmt.Errorf("%s is not a source", from)
	}
	r.SourceID = src.ID
	r.Filter = recipe.Filter{Tags: split(tags), ExcludeTags: split(exclude), Authors: split(authors)}
	for _, name := range split(to) {
		c, err := a.find(ctx, name)
		if err != nil {
			return err
		}
		tgt, err := a.newTarget(c)
		if err != nil {
			return err
		}
		tpl := tgt.DefaultTemplate()
		if template != "" {
			tpl = parseTemplate(template)
		}
		if err := tpl.Validate(); err != nil {
			return err
		}
		r.Targets = append(r.Targets, store.RecipeTarget{ID: c.ID, Template: tpl})
	}
	if err := a.store.AddRecipe(ctx, r); err != nil {
		return err
	}
	if r.DryRun {
		fmt.Fprintf(a.out, "Saved in dry run: nothing is published. To go live: crossbits recipe set %s --mode live\n", r.Name)
	} else {
		fmt.Fprintf(a.out, "Saved and live: what %s publishes from now on goes to %s after %s. What it already had does not.\n", from, to, r.Delay)
	}
	return nil
}

func checkDelay(d time.Duration) error {
	if d < 0 || d > maxDelay {
		return errors.New("the delay must be between 0 and 24h")
	}
	return nil
}

// parseTemplate lets a template be written in one line.
func parseTemplate(s string) recipe.Template {
	return recipe.Template(strings.ReplaceAll(s, `\n`, "\n"))
}

func split(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' })
}

func (a *app) recipeList(ctx context.Context) error {
	recipes, err := a.store.Recipes(ctx)
	if err != nil {
		return err
	}
	a.table("NAME\tFROM\tTO\tDELAY\tMODE\tSTATE", func(row func(...any)) {
		for _, r := range recipes {
			var to []string
			for _, t := range r.Targets {
				to = append(to, t.Name)
			}
			row(r.Name, r.SourceName, strings.Join(to, ","), r.Delay, mode(r), state(r))
		}
	})
	return nil
}

func mode(r store.Recipe) string {
	if r.DryRun {
		return "dry-run"
	}
	return "live"
}

func state(r store.Recipe) string {
	if r.Paused {
		return "paused: " + r.PauseReason
	}
	return "running"
}

func (a *app) recipeSet(ctx context.Context, r store.Recipe, args []string) error {
	var delay time.Duration
	var template, mode string
	given := map[string]bool{}
	var set *flag.FlagSet
	if _, err := flags(args, 0, func(fs *flag.FlagSet) {
		set = fs
		fs.DurationVar(&delay, "delay", 0, "")
		fs.StringVar(&template, "template", "", "")
		fs.StringVar(&mode, "mode", "", "")
	}); err != nil {
		return err
	}
	set.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if len(given) == 0 {
		return errUsage
	}
	// Everything is checked before anything is saved.
	if given["delay"] {
		if err := checkDelay(delay); err != nil {
			return err
		}
	}
	tpl := parseTemplate(template)
	if given["template"] {
		if err := tpl.Validate(); err != nil {
			return err
		}
	}
	if given["mode"] && mode != "live" && mode != "dry-run" {
		return errors.New("the mode is live or dry-run")
	}
	if given["delay"] {
		if err := a.store.SetDelay(ctx, r.ID, delay); err != nil {
			return err
		}
	}
	if given["template"] {
		if err := a.store.SetTemplate(ctx, r.ID, tpl); err != nil {
			return err
		}
	}
	if given["mode"] {
		return a.store.SetDryRun(ctx, r.ID, mode == "dry-run")
	}
	return nil
}

func (a *app) recipeResume(ctx context.Context, r store.Recipe, args []string) error {
	var send, discard bool
	if _, err := flags(args, 0, func(fs *flag.FlagSet) {
		fs.BoolVar(&send, "send-pending", false, "")
		fs.BoolVar(&discard, "discard-pending", false, "")
	}); err != nil {
		return err
	}
	n, err := a.store.CountPending(ctx, r.ID)
	if err != nil {
		return err
	}
	switch {
	case send && discard:
		return errUsage
	case n > 0 && !send && !discard:
		return fmt.Errorf("%d deliveries wait. Add --send-pending to publish them or --discard-pending to forget them", n)
	case discard:
		if _, err := a.store.CancelPending(ctx, r.ID, "discarded when the recipe was resumed"); err != nil {
			return err
		}
	}
	return a.store.Resume(ctx, r.ID, time.Now())
}

// sourceOf opens the source of a recipe.
func (a *app) sourceOf(ctx context.Context, r store.Recipe) (source.Source, error) {
	v, err := a.unlock(ctx)
	if err != nil {
		return nil, err
	}
	c, err := a.store.ConnectionByID(ctx, r.SourceID)
	if err != nil {
		return nil, err
	}
	secret, err := c.Secret(v)
	if err != nil {
		return nil, err
	}
	return a.newSource(c, secret)
}

func (a *app) test(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errUsage
	}
	r, err := a.findRecipe(ctx, args[0])
	if err != nil {
		return err
	}
	src, err := a.sourceOf(ctx, r)
	if err != nil {
		return err
	}
	item, err := src.Latest(ctx)
	if err != nil {
		return err
	}
	if !r.Filter.Match(item) {
		fmt.Fprintf(a.out, "The recipe's filter leaves out the latest item, %q.\n\n", item.Title)
	}
	for _, t := range r.Targets {
		c, err := a.store.ConnectionByID(ctx, t.ID)
		if err != nil {
			return err
		}
		tgt, err := a.newTarget(c)
		if err != nil {
			return err
		}
		post, err := tgt.Render(item, t.Template)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "--- %s (%s), %d of %d characters ---\n%s\n\n", t.Name, c.Address,
			recipe.Length(post.Text), tgt.Limits().MaxChars, post.Text)
	}
	fmt.Fprintln(a.out, "Nothing was published.")
	return nil
}

func (a *app) deliver(ctx context.Context, args []string) error {
	var last, now bool
	var ref string
	pos, err := flags(args, 1, func(fs *flag.FlagSet) {
		fs.BoolVar(&last, "latest", false, "")
		fs.BoolVar(&now, "now", false, "")
		fs.StringVar(&ref, "post", "", "")
	})
	if err != nil {
		return err
	}
	if last == (ref != "") {
		return errors.New("choose the item with --latest or --post <id or slug>")
	}
	r, err := a.findRecipe(ctx, pos[0])
	if err != nil {
		return err
	}
	src, err := a.sourceOf(ctx, r)
	if err != nil {
		return err
	}
	var item source.Item
	if last {
		item, err = src.Latest(ctx)
	} else {
		item, err = src.Get(ctx, ref)
	}
	if err != nil {
		return err
	}
	due := time.Now()
	if !now {
		due = due.Add(r.Delay)
	}
	created, err := a.store.Enqueue(ctx, r, item, true, time.Now(), due)
	if err != nil {
		return err
	}
	for _, d := range created {
		fmt.Fprintf(a.out, "#%d %q goes to %s at %s (%s)\n", d.ID, d.Title, d.TargetName, date(d.DueAt), mode(r))
	}
	if len(created) < len(r.Targets) {
		fmt.Fprintf(a.out, "%q already has a delivery for some targets, so it is not repeated there. See `crossbits deliveries`.\n", item.Title)
	}
	if r.Paused {
		fmt.Fprintf(a.out, "The recipe is paused (%s): nothing goes out until it is resumed.\n", r.PauseReason)
	}
	return nil
}

func (a *app) deliveries(ctx context.Context, args []string) error {
	limit := 20
	if _, err := flags(args, 0, func(fs *flag.FlagSet) { fs.IntVar(&limit, "limit", limit, "") }); err != nil {
		return err
	}
	list, err := a.store.Deliveries(ctx, limit)
	if err != nil {
		return err
	}
	a.printDeliveries(list)
	return nil
}

func (a *app) printDeliveries(list []store.Delivery) {
	a.table("ID\tSTATE\tTARGET\tTITLE\tWHEN\tDETAILS", func(row func(...any)) {
		for _, d := range list {
			when, details := d.DueAt, d.Note
			if d.State == store.Sent {
				when = d.SentAt
				if d.RemoteURL != "" {
					details = d.RemoteURL
				}
			}
			row(d.ID, d.State, d.TargetName, oneLine(d.Title, 50), date(when), oneLine(details, 120))
		}
	})
}

func oneLine(s string, max int) string {
	return recipe.Shorten(strings.Join(strings.Fields(s), " "), max)
}

func (a *app) findDelivery(ctx context.Context, args []string) (store.Delivery, error) {
	if len(args) == 0 {
		return store.Delivery{}, errUsage
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(args[0], "#"), 10, 64)
	if err != nil {
		return store.Delivery{}, errUsage
	}
	d, err := a.store.Delivery(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		err = fmt.Errorf("there is no delivery %d", id)
	}
	return d, err
}

func (a *app) cancel(ctx context.Context, args []string) error {
	d, err := a.findDelivery(ctx, args)
	if err != nil {
		return err
	}
	ok, err := a.store.Finish(ctx, d.ID, store.Pending, store.Cancelled, "by hand")
	if err != nil {
		return err
	}
	if !ok {
		return a.wrongState(ctx, d.ID, "only a pending delivery can be cancelled")
	}
	fmt.Fprintf(a.out, "Cancelled: %q does not go to %s.\n", d.Title, d.TargetName)
	return nil
}

func (a *app) wrongState(ctx context.Context, id int64, rule string) error {
	d, err := a.store.Delivery(ctx, id)
	if err != nil {
		return err
	}
	return fmt.Errorf("delivery %d is %s: %s", id, d.State, rule)
}

func (a *app) retry(ctx context.Context, args []string) error {
	d, err := a.findDelivery(ctx, args)
	if err != nil {
		return err
	}
	var notPublished bool
	if _, err := flags(args, 1, func(fs *flag.FlagSet) { fs.BoolVar(&notPublished, "not-published", false, "") }); err != nil {
		return err
	}
	switch d.State {
	case store.Failed, store.Cancelled, store.Expired, store.DryRun:
	case store.Doubtful:
		if !notPublished {
			return fmt.Errorf("it may already be on %s. Look there first and add --not-published if it is not", d.TargetName)
		}
	default:
		return a.wrongState(ctx, d.ID, "there is nothing to retry")
	}
	if d.RecipeID == 0 {
		return errors.New("its recipe was removed")
	}
	ok, err := a.store.Requeue(ctx, d, time.Now())
	if err != nil {
		return err
	}
	if !ok {
		return a.wrongState(ctx, d.ID, "it changed while you were asking")
	}
	fmt.Fprintf(a.out, "%q goes to %s now.\n", d.Title, d.TargetName)
	return nil
}

func (a *app) markSent(ctx context.Context, args []string) error {
	d, err := a.findDelivery(ctx, args)
	if err != nil {
		return err
	}
	ok, err := a.store.SettleSent(ctx, d.ID, time.Now())
	if err == nil && !ok {
		return a.wrongState(ctx, d.ID, "only a doubtful delivery needs this")
	}
	return err
}

func (a *app) status(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return errUsage
	}
	beat, err := queue.LastBeat(ctx, a.store)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Service last seen: %s\n\n", date(beat))
	if err := a.recipeList(ctx); err != nil {
		return err
	}
	for _, s := range []store.State{store.Pending, store.Doubtful, store.Failed} {
		list, err := a.store.DeliveriesIn(ctx, s)
		if err != nil {
			return err
		}
		if len(list) > 0 {
			fmt.Fprintf(a.out, "\n%d %s\n", len(list), s)
			a.printDeliveries(list[:min(len(list), 10)])
		}
	}
	notices, err := a.store.Notices(ctx, 5)
	if err != nil {
		return err
	}
	if len(notices) > 0 {
		fmt.Fprintln(a.out, "\nLast notices")
		for _, n := range notices {
			fmt.Fprintf(a.out, "%s  %s\n", date(n.CreatedAt), n.Text)
		}
	}
	return nil
}
