// Package queue is the service itself: it asks the sources what is new, waits the margin and publishes each
// item once per target.
package queue

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const (
	PollEvery   = 2 * time.Minute  // after a failure. Each source says how often when all is well
	MaxAge      = 48 * time.Hour   // an older item is never published by itself
	MaxPerHour  = 3                // more items than this in an hour pause the recipe
	sendTimeout = 25 * time.Second // less than the grace of docker stop

	renewEvery  = 6 * time.Hour       // how often the dates of the credentials are looked at
	renewBefore = 53 * 24 * time.Hour // of the 60 days of a credential, so there are weeks to fix what fails
	warnBefore  = 7 * 24 * time.Hour

	metaHeartbeat = "heartbeat"
	metaAlerts    = "alert_connection"
	metaPaused    = "paused"
	metaLanguage  = "language"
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
	renewals  map[int64]renewal
	nextRenew time.Time
	foreign   map[string]bool // items already reported for linking to another site
	nextAlert time.Time
	lastBeat  time.Time
}

// poll is how reading a source is going. It lives in memory: a restart just asks again.
type poll struct {
	next     time.Time
	every    time.Duration
	queued   map[string]string // what each recipe already took, so nothing is written again while it stays the same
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
		if err := e.doubt(ctx, d, text.New("the service stopped while it was publishing")); err != nil {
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
	}{{"read the sources", e.pollAll}, {"renew the credentials", e.renewAll}, {"publish", e.publishDue}, {"send alerts", e.alert}, {"save the heartbeat", e.beat}} {
		if ctx.Err() != nil {
			return
		}
		if err := f.run(ctx); err != nil && ctx.Err() == nil {
			e.Log.Error("could not "+f.name, "error", err)
		}
	}
}

func (e *Engine) notice(ctx context.Context, format string, args ...any) {
	notice := text.New(format, args...)
	e.Log.Warn(notice.String())
	if err := e.Store.AddNotice(ctx, notice); err != nil {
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
		p.every, err = e.read(ctx, c, p, recipes)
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
		p.failures, p.reported, p.next = 0, false, now.Add(p.every)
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
		e.notice(ctx, "%s cannot be read, so nothing new is published from it: %s", c.Name, err)
	}
}

func (e *Engine) open(c store.Connection) (source.Source, error) {
	secret, err := c.Secret(e.Vault)
	if err != nil {
		return nil, err
	}
	return e.Source(c, secret)
}

// read queues what is new and returns how long to wait until the next time.
func (e *Engine) read(ctx context.Context, c store.Connection, p *poll, recipes []store.Recipe) (time.Duration, error) {
	src, err := e.open(c)
	if err != nil {
		return 0, err
	}
	return src.Every(), e.readFrom(ctx, src, c, p, recipes)
}

func (e *Engine) readFrom(ctx context.Context, src source.Source, c store.Connection, p *poll, recipes []store.Recipe) error {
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
	queued := map[string]string{}
	for _, item := range items {
		if !src.Owns(item.URL) {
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
			key, state := fmt.Sprint(r.ID, "/", item.ExternalID), fmt.Sprint(item, r.Since, r.Targets)
			queued[key] = state
			if p.queued[key] == state {
				continue
			}
			to := r
			to.Targets = slices.DeleteFunc(slices.Clone(r.Targets), func(t store.RecipeTarget) bool { return !item.PublishedAt.After(t.Since) })
			created, err := e.Store.Enqueue(ctx, to, item, false, now, now.Add(r.Delay))
			if err != nil {
				return err
			}
			for _, d := range created {
				e.announce(ctx, r, d)
			}
		}
	}
	p.queued = queued
	for _, r := range recipes {
		n, err := e.Store.CountQueued(ctx, r.ID, latest(r.BurstSince, now.Add(-time.Hour)))
		if err != nil {
			return err
		}
		if n > MaxPerHour {
			if err := e.pause(ctx, r.ID, r.Name, text.New("%s new items in an hour", n)); err != nil {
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
		e.notice(ctx, "#%s %q waits for %s: the recipe %s is paused", d.ID, d.Title, d.TargetName, r.Name)
		return
	}
	e.notice(ctx, "#%s %q goes to %s in %s min. You can stop it in the panel",
		d.ID, d.Title, d.TargetName, int(r.Delay.Minutes()))
}

func (e *Engine) pause(ctx context.Context, id int64, name string, reason text.Message) error {
	paused, err := e.Store.Pause(ctx, id, reason)
	if err == nil && paused {
		e.notice(ctx, "The recipe %s is paused: %s. Look at what waits before you resume it", name, reason)
	}
	return err
}

// ---------- credentials that expire ----------

// renewal is what was already said about a credential. It lives in memory, as the polls do.
type renewal struct {
	version  time.Time // when the connection last changed
	reported bool
	expired  bool
}

func (e *Engine) renewAll(ctx context.Context) error {
	now := e.Now()
	if now.Before(e.nextRenew) {
		return nil
	}
	connections, err := e.Store.Connections(ctx)
	if err != nil {
		return err
	}
	if e.renewals == nil {
		e.renewals = map[int64]renewal{}
	}
	for _, c := range connections {
		if c.ExpiresAt.IsZero() || c.ExpiresAt.Sub(now) > renewBefore {
			continue
		}
		r := e.renewals[c.ID]
		if !r.version.Equal(c.UpdatedAt) {
			r = renewal{version: c.UpdatedAt}
		}
		e.renew(ctx, c, &r)
		if ctx.Err() != nil {
			return nil
		}
		e.renewals[c.ID] = r
	}
	e.nextRenew = now.Add(renewEvery)
	return nil
}

func (e *Engine) renew(ctx context.Context, c store.Connection, r *renewal) {
	day := c.ExpiresAt.Format("2006-01-02")
	if !e.Now().Before(c.ExpiresAt) {
		if !r.expired {
			r.expired = true
			e.notice(ctx, "The credential of %s stopped working on %s. Make another one and save it in the panel", c.Name, day)
		}
		return
	}
	err := e.renewOne(ctx, c)
	if err == nil {
		if r.reported {
			e.notice(ctx, "The credential of %s is renewed", c.Name)
		}
		return
	}
	if ctx.Err() != nil {
		return
	}
	e.Log.Warn("could not renew a credential", "connection", c.Name, "expires", c.ExpiresAt, "error", err)
	var te *target.Error
	refused := errors.As(err, &te) && te.Outcome == target.Rejected
	if !r.reported && (refused || c.ExpiresAt.Sub(e.Now()) < warnBefore) {
		r.reported = true
		e.notice(ctx, "The credential of %s cannot be renewed and stops working on %s: %s. Make another one and save it in the panel", c.Name, day, err)
	}
}

func (e *Engine) renewOne(ctx context.Context, c store.Connection) error {
	tgt, err := e.Target(c)
	if err != nil {
		return err
	}
	x, ok := tgt.(target.Renewer)
	if !ok {
		return text.Errorf("only a person can do it")
	}
	cred, err := c.Secret(e.Vault)
	if err != nil {
		return err
	}
	cred, c.ExpiresAt, err = x.Renew(ctx, cred)
	if err != nil {
		return err
	}
	// The old one may not work any more, so stopping the service does not interrupt this.
	saved, err := e.Store.RenewSecret(context.WithoutCancel(ctx), e.Vault, c, cred)
	if err == nil && saved {
		e.Log.Info("credential renewed", "connection", c.Name, "expires", c.ExpiresAt)
	}
	return err
}

// ---------- publishing ----------

func (e *Engine) publishDue(ctx context.Context) error {
	for ctx.Err() == nil {
		if paused, err := Paused(ctx, e.Store); err != nil || paused {
			return err
		}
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
	r, err := e.Store.RecipeByID(ctx, d.RecipeID)
	if err != nil {
		return err
	}
	if !d.Manual {
		if d.PublishedAt.Before(now.Add(-MaxAge)) {
			return e.end(ctx, d, store.Expired, text.New("it is more than 48 hours old"))
		}
		n, err := e.Store.CountPublished(ctx, d, latest(r.BurstSince, now.Add(-time.Hour)))
		if err != nil {
			return err
		}
		if n >= MaxPerHour {
			return e.pause(ctx, r.ID, r.Name, text.New("it already published %s items in an hour", n))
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
		e.notice(ctx, "#%s waits: %s reached its limit of %s publications a day", d.ID, d.TargetName, limit)
		return e.postpone(ctx, d, sent[len(sent)-limit].Add(24*time.Hour+time.Second), text.New("daily limit"))
	}

	// The item is read again, so a post corrected or removed during the margin goes out corrected or not at all.
	from, err := e.Store.ConnectionByID(ctx, d.SourceID)
	if err != nil {
		return err
	}
	src, err := e.open(from)
	if err != nil {
		return e.postpone(ctx, d, now.Add(10*time.Minute), text.New("%s: %s", from.Name, err))
	}
	item, err := src.Get(ctx, d.ExternalID)
	var past *source.NotListed
	if errors.As(err, &past) {
		if d.PublishedAt.Before(past.Oldest) {
			item, err = e.Store.Item(ctx, d.SourceID, d.ExternalID) // as it was when it was found
		} else {
			err = source.ErrGone
		}
	}
	switch {
	case ctx.Err() != nil:
		return nil
	case errors.Is(err, source.ErrGone):
		return e.end(ctx, d, store.Cancelled, text.Of(err))
	case errors.Is(err, source.ErrAuth):
		return e.postpone(ctx, d, now.Add(10*time.Minute), text.Of(err))
	case err != nil:
		return e.postpone(ctx, d, now.Add(PollEvery), text.Of(err))
	case !src.Owns(item.URL):
		return e.end(ctx, d, store.Failed, text.New("its link does not belong to %s", from.Address))
	case !d.Manual && !r.Filter.Match(item):
		return e.end(ctx, d, store.Cancelled, text.New("it does not match the recipe any more"))
	}
	tpl := tgt.DefaultTemplate()
	for _, t := range r.Targets {
		if t.ID == d.TargetID {
			tpl = t.Template
		}
	}
	post, err := tgt.Render(item, tpl)
	if err != nil {
		return e.end(ctx, d, store.Failed, text.Of(err))
	}
	if r.DryRun {
		e.Log.Info("dry run: this would be published", "id", d.ID, "target", d.TargetName, "text", post.Text)
		_, err := e.Store.Finish(ctx, d.ID, store.Pending, store.DryRun, text.Plain(post.Text))
		return err
	}
	cred, err := to.Secret(e.Vault)
	if err != nil {
		return e.postpone(ctx, d, now.Add(10*time.Minute), text.New("%s: %s", to.Name, err))
	}

	// From here on, stopping the service does not interrupt the request nor saving its result.
	ctx = context.WithoutCancel(ctx)
	if ok, err := e.Store.StartSending(ctx, d.ID); err != nil || !ok {
		return err // not ok: it was cancelled a moment ago
	}
	d.Attempts++
	post.Key = fmt.Sprintf("crossbits-%d-%s", d.ID, d.ExternalID)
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

func (e *Engine) failed(ctx context.Context, d store.Delivery, err error) error {
	outcome, after := target.Doubtful, time.Duration(0)
	var te *target.Error
	if errors.As(err, &te) {
		outcome, after = te.Outcome, te.After
	}
	switch {
	case outcome == target.Doubtful:
		return e.doubt(ctx, d, text.Of(err))
	case outcome == target.Retry && d.Attempts <= len(backoff):
		wait := max(after, backoff[d.Attempts-1])
		e.Log.Warn("not published, it will be tried again", "id", d.ID, "target", d.TargetName, "in", wait, "error", err)
		_, err := e.Store.Postpone(ctx, d.ID, store.Sending, e.Now().Add(wait), text.Of(err))
		return err
	}
	if _, err2 := e.Store.Finish(ctx, d.ID, store.Sending, store.Failed, text.Of(err)); err2 != nil {
		return err2
	}
	e.notice(ctx, "#%s %q was not published on %s: %s. Once it is fixed, publish it again from the panel", d.ID, d.Title, d.TargetName, err)
	return nil
}

func (e *Engine) doubt(ctx context.Context, d store.Delivery, reason text.Message) error {
	if _, err := e.Store.Finish(ctx, d.ID, store.Sending, store.Doubtful, reason); err != nil {
		return err
	}
	e.notice(ctx, "#%s %q may or may not be on %s: %s. Look there and say which one it is in the panel",
		d.ID, d.Title, d.TargetName, reason)
	return nil
}

func (e *Engine) end(ctx context.Context, d store.Delivery, state store.State, note text.Message) error {
	ok, err := e.Store.Finish(ctx, d.ID, store.Pending, state, note)
	if err == nil && ok {
		e.notice(ctx, "#%s %q is not published on %s: %s", d.ID, d.Title, d.TargetName, note)
	}
	return err
}

func (e *Engine) postpone(ctx context.Context, d store.Delivery, due time.Time, note text.Message) error {
	e.Log.Warn("postponed", "id", d.ID, "until", due, "reason", note.String())
	_, err := e.Store.Postpone(ctx, d.ID, store.Pending, due, note)
	return err
}

// SetPaused stops every publication, or lets them go on. The sources are still read, so nothing is lost
// while it waits, except what gets older than MaxAge.
func SetPaused(ctx context.Context, s *store.Store, paused bool) error {
	return s.SetMeta(ctx, metaPaused, []byte(strconv.FormatBool(paused)))
}

func Paused(ctx context.Context, s *store.Store) (bool, error) {
	v, err := s.Meta(ctx, metaPaused)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return string(v) == "true", err
}

// Language is the one of the panel and the alerts. It is empty until somebody chooses it.
func Language(ctx context.Context, s *store.Store) (text.Lang, error) {
	v, err := s.Meta(ctx, metaLanguage)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	return text.Lang(v), err
}

func SetLanguage(ctx context.Context, s *store.Store, lang text.Lang) error {
	return s.SetMeta(ctx, metaLanguage, []byte(lang))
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
	lang, err := Language(ctx, e.Store)
	if err != nil {
		return err
	}
	body := ""
	for _, n := range notices {
		r := []rune(n.Text.In(lang))
		body += html.EscapeString(string(r[:min(len(r), 400)])) + "\n\n"
	}
	_, err = tgt.Publish(ctx, cred, target.Post{Text: body})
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
