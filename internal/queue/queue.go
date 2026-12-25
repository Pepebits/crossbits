// Package queue is the service itself: it asks the sources what is new, waits the margin and publishes each
// item once per target.
package queue

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"time"

	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/vault"
)

const (
	PollEvery   = 2 * time.Minute
	MaxAge      = 48 * time.Hour // an older item is never published by itself
	MaxPerHour  = 3              // more items than this in an hour pause the recipe
	sendTimeout = 20 * time.Second

	metaHeartbeat = "heartbeat"
	metaAlerts    = "alert_connection"
)

// Wait before each new attempt after a clear failure. After the last one the delivery fails.
var backoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour}

type Engine struct {
	Store  *store.Store
	Vault  *vault.Vault
	Log    *slog.Logger
	Now    func() time.Time
	Source func(store.Connection, vault.Secret) (source.Source, error)
	Target func(store.Connection) (target.Target, error)
	Tick   time.Duration // how often the queue is looked at

	polls     map[int64]*poll
	foreign   map[string]bool // items already reported for linking to another site
	nextAlert time.Time
	lastBeat  time.Time
}

// poll is how reading a source is going. It lives in memory: a restart just asks again.
type poll struct {
	next     time.Time
	failures int
	reported bool
	version  time.Time // when the connection last changed, to notice a new credential at once
}

// Run works until ctx ends. A publication in progress is always finished first.
func (e *Engine) Run(ctx context.Context) error {
	if err := e.Recover(ctx); err != nil {
		return err
	}
	t := time.NewTicker(e.Tick)
	defer t.Stop()
	for {
		e.Step(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Recover runs once at the start. A delivery still in "sending" means the service died during the request,
// so nobody knows whether it was published.
func (e *Engine) Recover(ctx context.Context) error {
	stuck, err := e.Store.DeliveriesIn(ctx, store.Sending)
	if err != nil {
		return err
	}
	for _, d := range stuck {
		if err := e.doubt(ctx, d, "the service stopped while it was publishing"); err != nil {
			return err
		}
	}
	return nil
}

// Step does everything that is due now.
func (e *Engine) Step(ctx context.Context) {
	for _, f := range []struct {
		name string
		run  func(context.Context) error
	}{{"read the sources", e.pollAll}, {"publish", e.publishDue}, {"send alerts", e.alert}, {"save the heartbeat", e.beat}} {
		if ctx.Err() != nil {
			return
		}
		if err := f.run(ctx); err != nil && ctx.Err() == nil {
			e.Log.Error("could not "+f.name, "error", err)
		}
	}
}

func (e *Engine) notice(ctx context.Context, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	e.Log.Warn(text)
	if err := e.Store.AddNotice(ctx, text); err != nil {
		e.Log.Error("could not save a notice", "error", err)
	}
}

// ---------- reading ----------

func (e *Engine) pollAll(ctx context.Context) error {
	recipes, err := e.Store.Recipes(ctx)
	if err != nil {
		return err
	}
	bySource := map[int64][]store.Recipe{}
	for _, r := range recipes {
		bySource[r.SourceID] = append(bySource[r.SourceID], r)
	}
	if e.polls == nil {
		e.polls, e.foreign = map[int64]*poll{}, map[string]bool{}
	}
	for id, recipes := range bySource {
		c, err := e.Store.ConnectionByID(ctx, id)
		if err != nil {
			return err
		}
		p := e.polls[id]
		if p == nil || !p.version.Equal(c.UpdatedAt) {
			p = &poll{version: c.UpdatedAt}
			e.polls[id] = p
		}
		if e.Now().Before(p.next) {
			continue
		}
		err = e.read(ctx, c, recipes)
		if ctx.Err() != nil {
			return nil
		}
		e.settle(ctx, c, p, err)
	}
	return nil
}

// settle decides when to read the source again and reports a source that stops working, once.
func (e *Engine) settle(ctx context.Context, c store.Connection, p *poll, err error) {
	now := e.Now()
	if err == nil {
		if p.reported {
			e.notice(ctx, "%s can be read again", c.Name)
		}
		p.failures, p.reported, p.next = 0, false, now.Add(PollEvery)
		return
	}
	p.failures++
	e.Log.Warn("could not read a source", "source", c.Name, "failures", p.failures, "error", err)
	refused := errors.Is(err, source.ErrAuth)
	if refused {
		// Ghost blocks an address for an hour or more after about a hundred wrong keys.
		p.next = now.Add(time.Hour)
	} else {
		p.next = now.Add(min(PollEvery<<min(p.failures-1, 4), 30*time.Minute))
	}
	if !p.reported && (refused || p.failures >= 5) {
		p.reported = true
		e.notice(ctx, "%s cannot be read, so nothing new is published from it: %v", c.Name, err)
	}
}

func (e *Engine) open(c store.Connection) (source.Source, error) {
	secret, err := c.Secret(e.Vault)
	if err != nil {
		return nil, err
	}
	return e.Source(c, secret)
}

func (e *Engine) read(ctx context.Context, c store.Connection, recipes []store.Recipe) error {
	src, err := e.open(c)
	if err != nil {
		return err
	}
	now := e.Now()
	oldest := now
	for _, r := range recipes {
		if from := latest(r.Since, now.Add(-MaxAge)); from.Before(oldest) {
			oldest = from
		}
	}
	items, err := src.List(ctx, oldest)
	if err != nil {
		return err
	}
	for _, item := range items {
		if !source.SameSite(c.Address, item.URL) {
			if key := fmt.Sprint(c.ID, "/", item.ExternalID); !e.foreign[key] {
				e.foreign[key] = true
				e.notice(ctx, "%q is not published: its link does not belong to %s", item.Title, c.Address)
			}
			continue
		}
		for _, r := range recipes {
			if !item.PublishedAt.After(latest(r.Since, now.Add(-MaxAge))) || !r.Filter.Match(item) {
				continue
			}
			created, err := e.Store.Enqueue(ctx, r, item, false, now, now.Add(r.Delay))
			if err != nil {
				return err
			}
			for _, d := range created {
				e.announce(ctx, r, d)
			}
		}
	}
	for _, r := range recipes {
		n, err := e.Store.CountQueued(ctx, r.ID, latest(r.BurstSince, now.Add(-time.Hour)))
		if err != nil {
			return err
		}
		if n > MaxPerHour {
			if err := e.pause(ctx, r.ID, r.Name, fmt.Sprintf("%d new items in an hour", n)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) announce(ctx context.Context, r store.Recipe, d store.Delivery) {
	if r.DryRun {
		e.Log.Info("queued in dry run", "id", d.ID, "title", d.Title, "target", d.TargetName)
		return
	}
	if r.Paused {
		e.notice(ctx, "#%d %q waits for %s: the recipe %s is paused", d.ID, d.Title, d.TargetName, r.Name)
		return
	}
	e.notice(ctx, "#%d %q goes to %s at %s. To stop it: crossbits cancel %d",
		d.ID, d.Title, d.TargetName, d.DueAt.Format("15:04 UTC"), d.ID)
}

func (e *Engine) pause(ctx context.Context, id int64, name, reason string) error {
	paused, err := e.Store.Pause(ctx, id, reason)
	if err == nil && paused {
		e.notice(ctx, "The recipe %s is paused: %s. Look at `crossbits deliveries` and then run `crossbits recipe resume %s`", name, reason, name)
	}
	return err
}

// ---------- publishing ----------

func (e *Engine) publishDue(ctx context.Context) error {
	for ctx.Err() == nil {
		d, err := e.Store.NextDue(ctx, e.Now())
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := e.publish(ctx, d); err != nil {
			return fmt.Errorf("delivery %d: %w", d.ID, err)
		}
	}
	return nil
}

// publish takes a due delivery one step further: every path changes its state, its time or its recipe.
func (e *Engine) publish(ctx context.Context, d store.Delivery) error {
	now := e.Now()
	r, err := e.recipe(ctx, d.RecipeID)
	if err != nil {
		return err
	}
	if !d.Manual {
		if d.PublishedAt.Before(now.Add(-MaxAge)) {
			return e.end(ctx, d, store.Expired, "it is more than 48 hours old")
		}
		n, err := e.Store.CountPublished(ctx, d, latest(r.BurstSince, now.Add(-time.Hour)))
		if err != nil {
			return err
		}
		if n >= MaxPerHour {
			return e.pause(ctx, r.ID, r.Name, fmt.Sprintf("it already published %d items in an hour", n))
		}
	}

	to, err := e.Store.ConnectionByID(ctx, d.TargetID)
	if err != nil {
		return err
	}
	tgt, err := e.Target(to)
	if err != nil {
		return err
	}
	sent, err := e.Store.SentTo(ctx, d.TargetID, now.Add(-24*time.Hour))
	if err != nil {
		return err
	}
	if limit := tgt.Limits().PerDay; len(sent) >= limit {
		e.notice(ctx, "#%d waits: %s reached its limit of %d publications a day", d.ID, d.TargetName, limit)
		return e.postpone(ctx, d, sent[len(sent)-limit].Add(24*time.Hour+time.Second), "daily limit")
	}

	// The item is read again, so a post corrected or removed during the margin goes out corrected or not at all.
	from, err := e.Store.ConnectionByID(ctx, d.SourceID)
	if err != nil {
		return err
	}
	src, err := e.open(from)
	if err != nil {
		return e.postpone(ctx, d, now.Add(10*time.Minute), from.Name+": "+err.Error())
	}
	item, err := src.Get(ctx, d.ExternalID)
	switch {
	case ctx.Err() != nil:
		return nil
	case errors.Is(err, source.ErrGone):
		return e.end(ctx, d, store.Cancelled, err.Error())
	case errors.Is(err, source.ErrAuth):
		return e.postpone(ctx, d, now.Add(10*time.Minute), err.Error())
	case err != nil:
		return e.postpone(ctx, d, now.Add(PollEvery), err.Error())
	case !source.SameSite(from.Address, item.URL):
		return e.end(ctx, d, store.Failed, "its link does not belong to "+from.Address)
	case !d.Manual && !r.Filter.Match(item):
		return e.end(ctx, d, store.Cancelled, "it does not match the recipe any more")
	}
	tpl := tgt.DefaultTemplate()
	for _, t := range r.Targets {
		if t.ID == d.TargetID {
			tpl = t.Template
		}
	}
	post, err := tgt.Render(item, tpl)
	if err != nil {
		return e.end(ctx, d, store.Failed, err.Error())
	}
	if r.DryRun {
		e.Log.Info("dry run: this would be published", "id", d.ID, "target", d.TargetName, "text", post.Text)
		_, err := e.Store.Finish(ctx, d.ID, store.Pending, store.DryRun, post.Text)
		return err
	}
	cred, err := to.Secret(e.Vault)
	if err != nil {
		return e.postpone(ctx, d, now.Add(10*time.Minute), to.Name+": "+err.Error())
	}

	// From here on, stopping the service does not interrupt the request nor saving its result.
	ctx = context.WithoutCancel(ctx)
	if ok, err := e.Store.StartSending(ctx, d.ID); err != nil || !ok {
		return err // not ok: it was cancelled a moment ago
	}
	d.Attempts++
	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	result, err := tgt.Publish(sendCtx, cred, post)
	if err == nil {
		e.Log.Info("published", "id", d.ID, "target", d.TargetName, "url", result.URL)
		_, err := e.Store.FinishSent(ctx, d.ID, e.Now(), result.URL)
		return err
	}
	return e.failed(ctx, d, err)
}

func (e *Engine) recipe(ctx context.Context, id int64) (store.Recipe, error) {
	recipes, err := e.Store.Recipes(ctx)
	if err != nil {
		return store.Recipe{}, err
	}
	for _, r := range recipes {
		if r.ID == id {
			return r, nil
		}
	}
	return store.Recipe{}, fmt.Errorf("recipe %d: %w", id, store.ErrNotFound)
}

func (e *Engine) failed(ctx context.Context, d store.Delivery, err error) error {
	outcome, after := target.Doubtful, time.Duration(0)
	var te *target.Error
	if errors.As(err, &te) {
		outcome, after = te.Outcome, te.After
	}
	switch {
	case outcome == target.Doubtful:
		return e.doubt(ctx, d, err.Error())
	case outcome == target.Retry && d.Attempts <= len(backoff):
		wait := max(after, backoff[d.Attempts-1])
		e.Log.Warn("not published, it will be tried again", "id", d.ID, "target", d.TargetName, "in", wait, "error", err)
		_, err := e.Store.Postpone(ctx, d.ID, store.Sending, e.Now().Add(wait), err.Error())
		return err
	}
	if _, err2 := e.Store.Finish(ctx, d.ID, store.Sending, store.Failed, err.Error()); err2 != nil {
		return err2
	}
	e.notice(ctx, "#%d %q was not published on %s: %v. Once fixed: crossbits retry %d", d.ID, d.Title, d.TargetName, err, d.ID)
	return nil
}

func (e *Engine) doubt(ctx context.Context, d store.Delivery, reason string) error {
	if _, err := e.Store.Finish(ctx, d.ID, store.Sending, store.Doubtful, reason); err != nil {
		return err
	}
	e.notice(ctx, "#%d %q may or may not be on %s: %s. Look there and run `crossbits mark-sent %d` if it is, or `crossbits retry %d --not-published` if it is not",
		d.ID, d.Title, d.TargetName, reason, d.ID, d.ID)
	return nil
}

func (e *Engine) end(ctx context.Context, d store.Delivery, state store.State, note string) error {
	ok, err := e.Store.Finish(ctx, d.ID, store.Pending, state, note)
	if err == nil && ok {
		e.notice(ctx, "#%d %q is not published on %s (%s): %s", d.ID, d.Title, d.TargetName, state, note)
	}
	return err
}

func (e *Engine) postpone(ctx context.Context, d store.Delivery, due time.Time, note string) error {
	e.Log.Warn("postponed", "id", d.ID, "until", due, "reason", note)
	_, err := e.Store.Postpone(ctx, d.ID, store.Pending, due, note)
	return err
}

// ---------- alerts and heartbeat ----------

// SetAlerts sends the notices from now on to a target too, usually a private chat. nil turns it off.
func SetAlerts(ctx context.Context, s *store.Store, c *store.Connection) error {
	id := ""
	if c != nil {
		id = strconv.FormatInt(c.ID, 10)
		if err := s.SetAlerted(ctx, 1<<62); err != nil {
			return err
		}
	}
	return s.SetMeta(ctx, metaAlerts, []byte(id))
}

// Alerts returns the connection that gets the notices, or ErrNotFound.
func Alerts(ctx context.Context, s *store.Store) (store.Connection, error) {
	v, err := s.Meta(ctx, metaAlerts)
	if err != nil {
		return store.Connection{}, err
	}
	id, _ := strconv.ParseInt(string(v), 10, 64)
	return s.ConnectionByID(ctx, id)
}

func (e *Engine) alert(ctx context.Context) error {
	if e.Now().Before(e.nextAlert) {
		return nil
	}
	to, err := Alerts(ctx, e.Store)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	notices, err := e.Store.UnalertedNotices(ctx, 8)
	if err != nil || len(notices) == 0 {
		return err
	}
	tgt, err := e.Target(to)
	if err != nil {
		return err
	}
	cred, err := to.Secret(e.Vault)
	if err != nil {
		e.nextAlert = e.Now().Add(10 * time.Minute)
		return err
	}
	text := ""
	for _, n := range notices {
		r := []rune(n.Text)
		text += html.EscapeString(string(r[:min(len(r), 400)])) + "\n\n"
	}
	_, err = tgt.Publish(ctx, cred, target.Post{Text: text})
	var te *target.Error
	if err != nil && errors.As(err, &te) && te.Outcome != target.Doubtful {
		e.nextAlert = e.Now().Add(max(te.After, 5*time.Minute))
		return err
	}
	return e.Store.SetAlerted(context.WithoutCancel(ctx), notices[len(notices)-1].ID)
}

func (e *Engine) beat(ctx context.Context) error {
	if now := e.Now(); now.Sub(e.lastBeat) >= time.Minute {
		if err := e.Store.SetMeta(ctx, metaHeartbeat, []byte(now.UTC().Format(time.RFC3339))); err != nil {
			return err
		}
		e.lastBeat = now
	}
	return nil
}

// LastBeat returns when the service last showed it was working. The zero time means never.
func LastBeat(ctx context.Context, s *store.Store) (time.Time, error) {
	v, err := s.Meta(ctx, metaHeartbeat)
	if errors.Is(err, store.ErrNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, string(v))
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
