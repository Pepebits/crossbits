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
	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/text"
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
		_, err := a.store.Pause(ctx, r.ID, text.New("by hand"))
		return err
	case args[0] == "remove":
		return a.store.RemoveRecipe(ctx, r.ID)
	}
	return errUsage
}

func (a *app) recipeAdd(ctx context.Context, args []string) error {
	var to, template string
	var f service.RecipeForm
	pos, err := flags(args, 1, func(fs *flag.FlagSet) {
		fs.StringVar(&f.From, "from", "", "")
		fs.StringVar(&to, "to", "", "")
		fs.StringVar(&template, "template", "", "")
		fs.StringVar(&f.Tags, "tag", "", "")
		fs.StringVar(&f.ExcludeTags, "exclude-tag", "", "")
		fs.StringVar(&f.Authors, "author", "", "")
		fs.DurationVar(&f.Delay, "delay", service.DefaultDelay, "")
		fs.BoolVar(&f.DryRun, "dry-run", false, "")
	})
	if err != nil {
		return err
	}
	f.Name, f.To, f.Templates = pos[0], strings.FieldsFunc(to, func(r rune) bool { return r == ',' || r == ' ' }), map[string]string{}
	for _, name := range f.To {
		f.Templates[name] = parseTemplate(template)
	}
	r, err := a.service.CreateRecipe(ctx, f)
	if err != nil {
		return err
	}
	if r.DryRun {
		fmt.Fprintf(a.out, "Saved in dry run: nothing is published. To go live: crossbits recipe set %s --mode live\n", r.Name)
	} else {
		fmt.Fprintf(a.out, "Saved and live: what %s publishes from now on goes to %s after %s. What it already had does not.\n", f.From, to, r.Delay)
	}
	return nil
}

// parseTemplate lets a template be written in one line.
func parseTemplate(s string) string { return strings.ReplaceAll(s, `\n`, "\n") }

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
		return "paused: " + r.PauseReason.String()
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
	f := service.FormOf(r)
	if given["delay"] {
		f.Delay = delay
	}
	if given["template"] {
		for _, name := range f.To {
			f.Templates[name] = parseTemplate(template)
		}
	}
	if given["mode"] {
		if mode != "live" && mode != "dry-run" {
			return errors.New("the mode is live or dry-run")
		}
		f.DryRun = mode == "dry-run"
	}
	return a.service.UpdateRecipe(ctx, r.ID, f)
}

func (a *app) recipeResume(ctx context.Context, r store.Recipe, args []string) error {
	var send, discard bool
	if _, err := flags(args, 0, func(fs *flag.FlagSet) {
		fs.BoolVar(&send, "send-pending", false, "")
		fs.BoolVar(&discard, "discard-pending", false, "")
	}); err != nil {
		return err
	}
	pending := service.AskPending
	switch {
	case send && discard:
		return errUsage
	case send:
		pending = service.SendPending
	case discard:
		pending = service.DiscardPending
	}
	if err := a.service.ResumeRecipe(ctx, r, pending); err != nil {
		if pending == service.AskPending {
			return fmt.Errorf("%w (--send-pending or --discard-pending)", err)
		}
		return err
	}
	return nil
}

func (a *app) test(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errUsage
	}
	r, err := a.findRecipe(ctx, args[0])
	if err != nil {
		return err
	}
	src, err := a.service.SourceOf(ctx, r)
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
	previews, err := a.service.Preview(ctx, r, item)
	if err != nil {
		return err
	}
	for _, p := range previews {
		fmt.Fprintf(a.out, "--- %s (%s), %d of %d characters ---\n%s\n\n", p.Target, p.Address, p.Length, p.Max, p.Text)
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
	src, err := a.service.SourceOf(ctx, r)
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
	created, err := a.service.Deliver(ctx, r, item, now)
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
	list, err := a.store.Deliveries(ctx, "", 0, limit)
	if err != nil {
		return err
	}
	a.printDeliveries(list)
	return nil
}

func (a *app) printDeliveries(list []store.Delivery) {
	a.table("ID\tSTATE\tTARGET\tTITLE\tWHEN\tDETAILS", func(row func(...any)) {
		for _, d := range list {
			when, details := d.DueAt, d.Note.String()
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
	if err := a.service.Cancel(ctx, d.ID); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Cancelled: %q does not go to %s.\n", d.Title, d.TargetName)
	return nil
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
	if err := a.service.Retry(ctx, d, notPublished); err != nil {
		if d.State == store.Doubtful && !notPublished {
			return fmt.Errorf("%w (--not-published)", err)
		}
		return err
	}
	fmt.Fprintf(a.out, "%q goes to %s now.\n", d.Title, d.TargetName)
	return nil
}

func (a *app) markSent(ctx context.Context, args []string) error {
	d, err := a.findDelivery(ctx, args)
	if err != nil {
		return err
	}
	return a.service.MarkSent(ctx, d.ID)
}

// pause stops or lets go every recipe at once.
func (a *app) pause(paused bool) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if len(args) > 0 {
			return errUsage
		}
		return queue.SetPaused(ctx, a.store, paused)
	}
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
	paused, err := queue.Paused(ctx, a.store)
	if err != nil {
		return err
	}
	if paused {
		fmt.Fprint(a.out, "Everything is paused: nothing is published until `crossbits resume`\n\n")
	}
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
