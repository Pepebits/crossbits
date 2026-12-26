package queue

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

var ctx = context.Background()

type fakeSource struct {
	items []source.Item
	err   error
	get   error // only of Get
	lists int
}

func (f *fakeSource) Owns(link string) bool { return source.SameSite("https://blog.test", link) }
func (f *fakeSource) Every() time.Duration  { return PollEvery }
func (f *fakeSource) List(_ context.Context, since time.Time) (out []source.Item, _ error) {
	f.lists++
	for _, i := range f.items {
		if i.PublishedAt.After(since) {
			out = append(out, i)
		}
	}
	return out, f.err
}

func (f *fakeSource) Get(_ context.Context, ref string) (source.Item, error) {
	if f.get != nil {
		return source.Item{}, f.get
	}
	for _, i := range f.items {
		if i.ExternalID == ref {
			return i, f.err
		}
	}
	return source.Item{}, errors.Join(f.err, source.ErrGone)
}

func (f *fakeSource) Latest(context.Context) (source.Item, error) {
	return f.items[len(f.items)-1], nil
}
func (f *fakeSource) Check(context.Context) (text.Message, error) { return text.Message{}, nil }

type fakeTarget struct {
	posts  []string
	keys   []string
	err    error
	perDay int
	during func()

	renewals int
	renewErr error
	renewing func()
	until    time.Time
}

func (f *fakeTarget) Limits() target.Limits            { return target.Limits{MaxChars: 1000, PerDay: f.perDay} }
func (f *fakeTarget) DefaultTemplate() recipe.Template { return "{title} {url}" }
func (f *fakeTarget) Render(i source.Item, t recipe.Template) (target.Post, error) {
	text, err := t.Render(i, 1000, func(s string) string { return s })
	return target.Post{Text: text}, err
}
func (f *fakeTarget) Publish(_ context.Context, _ vault.Secret, p target.Post) (target.Result, error) {
	f.posts = append(f.posts, p.Text)
	f.keys = append(f.keys, p.Key)
	if f.during != nil {
		f.during()
	}
	return target.Result{URL: "https://net.test/1"}, f.err
}
func (f *fakeTarget) Check(context.Context, vault.Secret) (text.Message, error) {
	return text.Message{}, nil
}
func (f *fakeTarget) Accept(_ context.Context, s vault.Secret) (vault.Secret, time.Time, error) {
	return s, time.Time{}, nil
}
func (f *fakeTarget) Renew(context.Context, vault.Secret) (vault.Secret, time.Time, error) {
	f.renewals++
	if f.renewing != nil {
		f.renewing()
	}
	return vault.NewSecret("renewed"), f.until, f.renewErr
}
func (f *fakeTarget) Preview(p target.Post) string { return p.Text }

// world is a service with a clock that the test moves.
type world struct {
	*testing.T
	*Engine
	now time.Time
	src *fakeSource
	tgt *fakeTarget
	n   int
}

const secretValue = "very-secret-credential"

func newWorld(t *testing.T, change func(*store.Recipe)) *world {
	t.Helper()
	w := &world{T: t, now: time.Now().UTC().Truncate(time.Second), src: &fakeSource{}, tgt: &fakeTarget{perDay: 100}}
	s, err := store.Open(ctx, t.TempDir())
	w.check(err)
	t.Cleanup(func() { s.Close() })
	v, err := vault.FromBase64(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	w.check(err)
	w.check(s.Unlock(ctx, v))
	w.check(s.AddConnection(ctx, v, store.Connection{Name: "blog", Kind: "ghost", Address: "https://blog.test"}, vault.NewSecret(secretValue)))
	w.check(s.AddConnection(ctx, v, store.Connection{Name: "channel", Kind: "telegram", Address: "@testing"}, vault.NewSecret(secretValue)))
	r := store.Recipe{Name: "main", SourceID: 1, Delay: 10 * time.Minute, Since: w.now,
		Targets: []store.RecipeTarget{{ID: 2, Template: "{title} {url}"}}}
	if change != nil {
		change(&r)
	}
	w.check(s.AddRecipe(ctx, r))
	w.Engine = &Engine{
		Store: s, Vault: v, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return w.now },
		Source: func(store.Connection, vault.Secret) (source.Source, error) { return w.src, nil },
		Target: func(store.Connection) (target.Target, error) { return w.tgt, nil },
	}
	return w
}

func (w *world) check(err error) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
}

// publish puts a post on the blog, published some time ago.
func (w *world) publish(ago time.Duration) *source.Item {
	w.n++
	id := fmt.Sprintf("p%d", w.n)
	w.src.items = append(w.src.items, source.Item{ExternalID: id, Title: "Post " + id, URL: "https://blog.test/" + id + "/", PublishedAt: w.now.Add(-ago)})
	return &w.src.items[len(w.src.items)-1]
}

// pass moves the clock and lets the service work.
func (w *world) pass(d time.Duration) {
	w.now = w.now.Add(d)
	w.Step(ctx)
}

func (w *world) expect(posts int, states ...store.State) {
	w.Helper()
	if len(w.tgt.posts) != posts {
		w.Fatalf("%d posts published, want %d: %q", len(w.tgt.posts), posts, w.tgt.posts)
	}
	list, err := w.Store.Deliveries(ctx, "", 0, 100)
	w.check(err)
	var got []store.State
	for i := len(list) - 1; i >= 0; i-- {
		got = append(got, list[i].State)
	}
	if fmt.Sprint(got) != fmt.Sprint(states) {
		w.Fatalf("states %v, want %v (%+v)", got, states, list)
	}
}

func (w *world) noticed(part string) bool {
	list, err := w.Store.Notices(ctx, 100)
	w.check(err)
	for _, n := range list {
		if strings.Contains(n.Text.String(), part) {
			return true
		}
	}
	return false
}

func (w *world) recipeNow() store.Recipe {
	r, err := w.Store.Recipe(ctx, "main")
	w.check(err)
	return r
}

func TestPublishesOnceAfterTheMargin(t *testing.T) {
	w := newWorld(t, nil)
	w.now = w.now.Add(time.Minute)
	w.publish(0)
	w.pass(0)
	w.expect(0, store.Pending)
	w.pass(9 * time.Minute)
	w.expect(0, store.Pending)
	w.pass(time.Minute)
	w.expect(1, store.Sent)
	for range 50 {
		w.pass(PollEvery)
	}
	w.expect(1, store.Sent)
	if w.tgt.posts[0] != "Post p1 https://blog.test/p1/" {
		t.Error(w.tgt.posts[0])
	}
}

func TestWhatWasThereBeforeTheRecipeIsNotPublished(t *testing.T) {
	w := newWorld(t, nil)
	w.publish(time.Minute)
	w.pass(0)
	w.expect(0)
}

func TestOldItemsAreNotPublished(t *testing.T) {
	w := newWorld(t, func(r *store.Recipe) { r.Since = r.Since.Add(-30 * 24 * time.Hour) })
	w.publish(49 * time.Hour)
	w.publish(47 * time.Hour)
	w.pass(0)
	w.expect(0, store.Pending)
	w.pass(2 * time.Hour) // it got too old while it waited
	w.expect(0, store.Expired)
}

func TestAnImportPausesTheRecipeBeforeAnythingGoesOut(t *testing.T) {
	w := newWorld(t, func(r *store.Recipe) { r.Delay = 0; r.Since = r.Since.Add(-time.Hour) })
	for range 40 {
		w.publish(time.Minute)
	}
	w.pass(0)
	w.pass(time.Hour)
	if r := w.recipeNow(); !r.Paused || len(w.tgt.posts) != 0 || !w.noticed("is paused") {
		t.Fatalf("paused %v, %d posts", r.Paused, len(w.tgt.posts))
	}
	// Even if a person resumes it, no more than 3 go out in an hour.
	w.check(w.Store.Resume(ctx, 1, w.now))
	w.pass(PollEvery)
	if r := w.recipeNow(); !r.Paused || len(w.tgt.posts) != MaxPerHour {
		t.Fatalf("paused %v, %d posts", r.Paused, len(w.tgt.posts))
	}
}

func TestDailyLimit(t *testing.T) {
	w := newWorld(t, func(r *store.Recipe) { r.Delay = 0 })
	w.tgt.perDay = 2
	for range 3 {
		w.now = w.now.Add(2 * time.Hour)
		w.publish(0)
		w.pass(0)
	}
	w.expect(2, store.Sent, store.Sent, store.Pending)
	w.pass(19 * time.Hour)
	w.expect(2, store.Sent, store.Sent, store.Pending)
	w.pass(2 * time.Hour)
	w.expect(3, store.Sent, store.Sent, store.Sent)
}

func TestChangesDuringTheMargin(t *testing.T) {
	t.Run("corrected", func(t *testing.T) {
		w := newWorld(t, nil)
		w.now = w.now.Add(time.Minute)
		p := w.publish(0)
		w.pass(0)
		p.Title = "Better title"
		w.pass(10 * time.Minute)
		w.expect(1, store.Sent)
		if !strings.HasPrefix(w.tgt.posts[0], "Better title") {
			t.Error(w.tgt.posts[0])
		}
	})
	t.Run("unpublished", func(t *testing.T) {
		w := newWorld(t, nil)
		w.now = w.now.Add(time.Minute)
		w.publish(0)
		w.pass(0)
		w.src.items = nil
		w.pass(10 * time.Minute)
		w.expect(0, store.Cancelled)
	})
	t.Run("cancelled by hand", func(t *testing.T) {
		w := newWorld(t, nil)
		w.now = w.now.Add(time.Minute)
		w.publish(0)
		w.pass(0)
		ok, err := w.Store.Finish(ctx, 1, store.Pending, store.Cancelled, text.New("by hand"))
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		w.pass(time.Hour)
		w.expect(0, store.Cancelled)
	})
	t.Run("excluded", func(t *testing.T) {
		w := newWorld(t, func(r *store.Recipe) { r.Filter.ExcludeTags = []string{"no"} })
		w.now = w.now.Add(time.Minute)
		p := w.publish(0)
		w.pass(0)
		p.Tags = []source.Term{{Slug: "no"}}
		w.pass(10 * time.Minute)
		w.expect(0, store.Cancelled)
	})
	t.Run("linked elsewhere", func(t *testing.T) {
		w := newWorld(t, nil)
		w.now = w.now.Add(time.Minute)
		p := w.publish(0)
		w.pass(0)
		p.URL = "https://evil.test/"
		w.pass(10 * time.Minute)
		w.expect(0, store.Failed)
	})
}

func TestLinksToOtherSitesAreNotQueued(t *testing.T) {
	w := newWorld(t, nil)
	w.now = w.now.Add(time.Minute)
	w.publish(0).URL = "https://evil.test/"
	w.pass(0)
	w.pass(time.Hour)
	w.expect(0)
	if !w.noticed("does not belong to") {
		t.Error("nobody was told")
	}
}

func TestDryRunPublishesNothing(t *testing.T) {
	w := newWorld(t, func(r *store.Recipe) { r.DryRun = true })
	w.now = w.now.Add(time.Minute)
	w.publish(0)
	w.pass(0)
	w.pass(10 * time.Minute)
	w.expect(0, store.DryRun)
	live := w.recipeNow()
	live.DryRun = false
	w.check(w.Store.UpdateRecipe(ctx, live, w.now))
	w.pass(time.Hour)
	w.expect(0, store.DryRun) // going live does not publish what was tried
}

func ready(t *testing.T) *world {
	w := newWorld(t, func(r *store.Recipe) { r.Delay = 0 })
	w.now = w.now.Add(time.Minute)
	w.publish(0)
	return w
}

func TestClearFailuresAreRetriedLaterAndLater(t *testing.T) {
	w := ready(t)
	w.tgt.err = &target.Error{Outcome: target.Retry, Err: errors.New("busy")}
	w.pass(0)
	w.expect(1, store.Pending)
	w.pass(59 * time.Second)
	w.expect(1, store.Pending)
	w.pass(time.Second)
	w.expect(2, store.Pending)
	w.tgt.err = nil
	w.pass(5 * time.Minute)
	w.expect(3, store.Sent)
	if k := w.tgt.keys; k[0] == "" || k[0] != k[1] || k[1] != k[2] {
		t.Errorf("the network cannot tell that they are the same post: %q", k)
	}
}

func TestRetriesEnd(t *testing.T) {
	w := ready(t)
	w.tgt.err = &target.Error{Outcome: target.Retry, Err: errors.New("busy")}
	for range 30 {
		w.pass(6 * time.Hour / 4)
	}
	w.expect(len(backoff)+1, store.Failed)
}

func TestTheNetworkSaysHowLongToWait(t *testing.T) {
	w := ready(t)
	w.tgt.err = &target.Error{Outcome: target.Retry, After: time.Hour, Err: errors.New("flood")}
	w.pass(0)
	w.pass(59 * time.Minute)
	w.expect(1, store.Pending)
}

func TestARejectionIsNotRetried(t *testing.T) {
	w := ready(t)
	w.tgt.err = &target.Error{Outcome: target.Rejected, Err: errors.New("no permission")}
	w.pass(0)
	w.pass(24 * time.Hour)
	w.expect(1, store.Failed)
	if !w.noticed("no permission") {
		t.Error("nobody was told")
	}
}

func TestADoubtIsNeverRepeated(t *testing.T) {
	for name, err := range map[string]error{
		"timeout": &target.Error{Outcome: target.Doubtful, Err: errors.New("cut")}, "unknown error": errors.New("other"),
	} {
		t.Run(name, func(t *testing.T) {
			w := ready(t)
			w.tgt.err = err
			w.pass(0)
			w.tgt.err = nil
			w.pass(24 * time.Hour)
			w.check(w.Recover(ctx))
			w.pass(time.Hour)
			w.expect(1, store.Doubtful)
			if !w.noticed("may or may not") {
				t.Error("nobody was told")
			}
			d, _ := w.Store.Delivery(ctx, 1)
			if ok, err := w.Store.Requeue(ctx, d, w.now); !ok || err != nil {
				t.Fatal(ok, err)
			}
			w.pass(0)
			w.expect(2, store.Sent)
		})
	}
}

func TestStoppingDuringARequestSavesItsResult(t *testing.T) {
	w := ready(t)
	c, cancel := context.WithCancel(ctx)
	w.tgt.during = cancel
	w.Step(c)
	w.expect(1, store.Sent)
}

func TestTheSourceFails(t *testing.T) {
	w := ready(t)
	w.src.err = errors.New("down")
	w.pass(0)
	w.expect(0)
	w.pass(PollEvery - time.Second)
	if w.src.lists != 1 {
		t.Fatalf("%d reads", w.src.lists)
	}
	for range 40 {
		w.pass(PollEvery)
	}
	if w.src.lists > 10 || !w.noticed("cannot be read") {
		t.Fatalf("%d reads", w.src.lists)
	}
	w.src.err = nil
	w.pass(30 * time.Minute)
	w.expect(1, store.Sent) // nothing was lost
	if !w.noticed("can be read again") {
		t.Error("nobody was told")
	}
}

func TestARefusedKeyIsNotInsisted(t *testing.T) {
	w := ready(t)
	w.src.err = source.ErrAuth
	for range 29 {
		w.pass(PollEvery)
	}
	if w.src.lists != 1 || !w.noticed("cannot be read") {
		t.Fatalf("%d reads", w.src.lists)
	}
	// A new key is tried at once.
	w.src.err = nil
	c, err := w.Store.Connection(ctx, "blog")
	w.check(err)
	time.Sleep(2 * time.Millisecond)
	w.check(w.Store.SetSecret(ctx, w.Vault, c, vault.NewSecret("new")))
	w.pass(0)
	w.expect(1, store.Sent)
}

func TestTheSourceFailsRightBeforePublishing(t *testing.T) {
	w := newWorld(t, nil)
	w.now = w.now.Add(time.Minute)
	w.publish(0)
	w.pass(0)
	w.src.err = errors.New("down")
	w.pass(10 * time.Minute)
	w.expect(0, store.Pending)
	w.src.err = nil
	w.pass(PollEvery)
	w.expect(1, store.Sent)
}

func TestTwoRecipesDoNotRepeatOnATarget(t *testing.T) {
	w := ready(t)
	r := w.recipeNow()
	r.Name = "second"
	w.check(w.Store.AddRecipe(ctx, r))
	w.pass(0)
	w.expect(1, store.Sent)
	// Nor does a recipe made again with the same name.
	w.check(w.Store.RemoveRecipe(ctx, 1))
	r.Name = "main"
	w.check(w.Store.AddRecipe(ctx, r))
	w.pass(PollEvery)
	w.expect(1, store.Sent)
}

func TestAPausedRecipePublishesNothing(t *testing.T) {
	w := ready(t)
	_, err := w.Store.Pause(ctx, 1, text.New("by hand"))
	w.check(err)
	w.pass(0)
	w.pass(time.Hour)
	w.expect(0, store.Pending)
	w.check(w.Store.Resume(ctx, 1, w.now))
	w.pass(0)
	w.expect(1, store.Sent)
}

func TestAlerts(t *testing.T) {
	w := ready(t)
	w.notice(ctx, "before")
	c, err := w.Store.Connection(ctx, "channel")
	w.check(err)
	w.check(SetAlerts(ctx, w.Store, &c))
	w.check(w.alert(ctx))
	if len(w.tgt.posts) != 0 {
		t.Fatalf("old notices were sent: %q", w.tgt.posts)
	}
	w.notice(ctx, "a <new> one")
	w.tgt.err = &target.Error{Outcome: target.Retry, Err: errors.New("busy")}
	w.alert(ctx)
	w.tgt.err = nil
	w.check(w.alert(ctx)) // too soon
	w.now = w.now.Add(5 * time.Minute)
	w.check(w.alert(ctx))
	w.now = w.now.Add(5 * time.Minute)
	w.check(w.alert(ctx))
	if len(w.tgt.posts) != 2 || w.tgt.posts[1] != "a &lt;new&gt; one\n\n" {
		t.Fatalf("%q", w.tgt.posts)
	}
}

func TestTheGeneralPause(t *testing.T) {
	w := ready(t)
	w.check(SetPaused(ctx, w.Store, true))
	w.pass(0)
	w.pass(time.Hour)
	w.expect(0, store.Pending)
	w.check(SetPaused(ctx, w.Store, false))
	w.pass(0)
	w.expect(1, store.Sent)
}

func TestChangingARecipeDoesNotPublishWhatWasThere(t *testing.T) {
	w := newWorld(t, func(r *store.Recipe) { r.Delay = 0; r.Filter.Tags = []string{"news"} })
	w.check(w.Store.AddConnection(ctx, w.Vault, store.Connection{Name: "other", Kind: "telegram", Address: "@other"}, vault.NewSecret(secretValue)))
	w.now = w.now.Add(time.Minute)
	w.publish(0) // without the tag
	tagged := w.publish(0)
	tagged.Tags = []source.Term{{Slug: "news"}}
	w.pass(0)
	w.expect(1, store.Sent)
	// Neither another filter nor another target make the old ones new.
	w.now = w.now.Add(time.Minute)
	r := w.recipeNow()
	r.Filter = recipe.Filter{}
	r.Targets = append(r.Targets, store.RecipeTarget{ID: 3, Template: "{url}"})
	w.check(w.Store.UpdateRecipe(ctx, r, w.now))
	w.pass(PollEvery)
	w.expect(1, store.Sent)
	w.publish(0)
	w.pass(PollEvery)
	w.expect(3, store.Sent, store.Sent, store.Sent)
}

func TestRemovingATargetCancelsWhatWaitsForIt(t *testing.T) {
	w := newWorld(t, nil)
	w.check(w.Store.AddConnection(ctx, w.Vault, store.Connection{Name: "other", Kind: "telegram", Address: "@other"}, vault.NewSecret(secretValue)))
	w.now = w.now.Add(time.Minute)
	w.publish(0)
	w.pass(0)
	r := w.recipeNow()
	r.Targets = []store.RecipeTarget{{ID: 3, Template: "{url}"}}
	w.check(w.Store.UpdateRecipe(ctx, r, w.now))
	w.pass(time.Hour)
	w.expect(0, store.Cancelled)
}

func TestWhatLeavesAFeedByAgeStillGoesOut(t *testing.T) {
	for _, c := range []struct {
		oldest time.Duration // of what the feed shows, after the item
		want   store.State
	}{{time.Hour, store.Sent}, {-time.Hour, store.Cancelled}} {
		w := newWorld(t, nil)
		w.publish(-time.Second)
		w.pass(0)
		w.pass(2 * time.Second)
		w.pass(PollEvery)
		d, err := w.Store.Delivery(ctx, 1)
		w.check(err)
		w.src.get = &source.NotListed{Oldest: d.PublishedAt.Add(c.oldest)}
		w.pass(time.Hour)
		if d, err = w.Store.Delivery(ctx, 1); err != nil || d.State != c.want {
			t.Errorf("%s: %s %v", c.oldest, d.State, err)
		}
	}
}

func TestAnItemIsOnlyWrittenWhenItChanges(t *testing.T) {
	w := newWorld(t, nil)
	item := w.publish(-time.Second)
	w.pass(PollEvery)
	marked := *item
	marked.Title = "Written by the test"
	w.check(w.Store.SaveItem(ctx, 1, marked))
	title := func() string {
		d, err := w.Store.Delivery(ctx, 1)
		w.check(err)
		return d.Title
	}
	if w.pass(PollEvery); title() != marked.Title {
		t.Error("it was written again without a change")
	}
	item.Title = "Corrected"
	if w.pass(PollEvery); title() != "Corrected" {
		t.Errorf("a correction was lost: %s", title())
	}
}

// expiring gives the target a credential that lasts some days.
func (w *world) expiring(days int) {
	c, err := w.Store.Connection(ctx, "channel")
	w.check(err)
	c.ExpiresAt = w.now.Add(time.Duration(days) * 24 * time.Hour)
	w.check(w.Store.SetSecret(ctx, w.Vault, c, vault.NewSecret("first")))
}

func (w *world) credential() (string, time.Time) {
	c, err := w.Store.Connection(ctx, "channel")
	w.check(err)
	s, err := c.Secret(w.Vault)
	w.check(err)
	return s.Reveal(), c.ExpiresAt
}

const day = 24 * time.Hour

func TestACredentialIsRenewedLongBeforeItExpires(t *testing.T) {
	w := newWorld(t, nil)
	w.pass(0)
	w.expiring(60)
	w.pass(6 * day)
	if w.tgt.renewals != 0 {
		t.Fatal("too early")
	}
	w.tgt.until = w.now.Add(61 * day)
	w.pass(2 * day)
	if s, until := w.credential(); s != "renewed" || !until.Equal(w.tgt.until) || w.tgt.renewals != 1 {
		t.Fatalf("%s until %s, %d times", s, until, w.tgt.renewals)
	}
	w.pass(day)
	if w.tgt.renewals != 1 {
		t.Error("it was renewed again")
	}
}

func TestACredentialThatCannotBeRenewed(t *testing.T) {
	w := newWorld(t, nil)
	w.expiring(50)
	w.tgt.renewErr = &target.Error{Outcome: target.Retry, Err: errors.New("down")}
	w.pass(0)
	w.pass(time.Hour)
	if w.tgt.renewals != 1 || w.noticed("cannot be renewed") {
		t.Fatalf("a failure that may pass: %d tries", w.tgt.renewals)
	}
	w.pass(44 * day)
	if !w.noticed("cannot be renewed") {
		t.Fatal("no notice in the last week")
	}
	w.pass(7 * day)
	w.pass(day)
	if n := w.tgt.renewals; n != 2 || !w.noticed("stopped working") {
		t.Fatalf("expired: %d tries", n)
	}
	list, err := w.Store.Notices(ctx, 100)
	w.check(err)
	if len(list) != 2 {
		t.Errorf("%d notices", len(list))
	}

	// Somebody saves another one, and Meta refuses it days later.
	w.expiring(50)
	w.tgt.renewErr = &target.Error{Outcome: target.Rejected, Err: errors.New("revoked")}
	w.pass(day)
	if !w.noticed("revoked") {
		t.Error("a refusal is not told at once")
	}
	w.tgt.renewErr, w.tgt.until = nil, w.now.Add(60*day)
	w.pass(day)
	if !w.noticed("is renewed") {
		t.Error("it does not say that it works again")
	}
}

func TestRenewingDoesNotUndoWhatAPersonSaved(t *testing.T) {
	w := newWorld(t, nil)
	w.expiring(50)
	w.tgt.until = w.now.Add(60 * day)
	w.tgt.renewing = func() {
		c, err := w.Store.Connection(ctx, "channel")
		w.check(err)
		w.check(w.Store.SetSecret(ctx, w.Vault, c, vault.NewSecret("by hand")))
	}
	w.pass(0)
	if s, _ := w.credential(); s != "by hand" {
		t.Errorf("the credential is %q", s)
	}
}
