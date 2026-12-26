package target

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/vault"
)

func threads(n *network) *Threads { return networks()[3].target(n).(*Threads) }

func TestThreadsPost(t *testing.T) {
	n := newNetwork(t, good())
	to := threads(n)
	post := rendered(t, to)
	r, err := to.Publish(t.Context(), vault.NewSecret(threadsLong), post)
	if err != nil || r.ID != "19" || r.URL != "https://www.threads.com/@blog/post/x" {
		t.Errorf("%+v %v", r, err)
	}
	form, _ := url.ParseQuery(n.last(tPrepare).body)
	if form.Get("text") != post.Text || form.Get("media_type") != "TEXT" || form.Get("link_attachment") != post.Item.URL || strings.Contains(post.Text, "@alguien") {
		t.Errorf("%v", form)
	}
	if n.last(tPublish).body != "creation_id=18" || n.last(tPublish).header.Get("Authorization") != "Bearer "+threadsLong {
		t.Errorf("%+v", n.last(tPublish))
	}
	n.answers[tLink] = `200 {"permalink":"https://evil.test/"}`
	if r, err := to.Publish(t.Context(), vault.NewSecret(threadsLong), post); err != nil || r.URL != "" {
		t.Errorf("a link to another site: %+v %v", r, err)
	}
}

// When the answer is lost, Threads knows whether the post went out.
func TestThreadsSettlesADoubt(t *testing.T) {
	for status, published := range map[string]bool{"PUBLISHED": true, "FINISHED": false, "IN_PROGRESS": false} {
		n := newNetwork(t, good())
		n.answers[tPublish] = "cut"
		to := threads(n)
		looks := 0
		n.during = func(what string) {
			if what == tStatus {
				if looks++; looks > 1 {
					n.answers[tStatus] = `200 {"status":"` + status + `"}`
				}
			}
			if what == tPublish && looks > 1 {
				n.answers[tPublish] = `200 {"id":"19"}`
			}
		}
		r, err := to.Publish(t.Context(), vault.NewSecret(threadsLong), rendered(t, to))
		var e *Error
		if published && (err != nil || r.URL == "") || !published && (!errors.As(err, &e) || e.Outcome != Doubtful || n.count(tPublish) != 1) {
			t.Errorf("%s: %+v %v, sent %d times", status, r, err, n.count(tPublish))
		}
	}
}

func TestThreadsWaitsUntilItIsReady(t *testing.T) {
	for answer, want := range map[string]Outcome{`200 {"status":"IN_PROGRESS"}`: Retry, `200 {"status":"ERROR","error_message":"UNKNOWN"}`: Rejected, `500 {}`: Retry} {
		n := newNetwork(t, good())
		n.answers[tStatus] = answer
		to := threads(n)
		_, err := to.Publish(t.Context(), vault.NewSecret(threadsLong), rendered(t, to))
		var e *Error
		if !errors.As(err, &e) || e.Outcome != want || n.count(tPublish) != 0 {
			t.Errorf("%s: %v, sent %d times", answer, err, n.count(tPublish))
		}
	}
}

// Meta answers 400 to almost everything, so what it says inside decides.
func TestThreadsFailuresThatPass(t *testing.T) {
	limited, passing := `400 {"error":{"message":"Limit","code":4}}`, `400 {"error":{"message":"Wait","code":2,"is_transient":true}}`
	for _, c := range []struct {
		call, answer string
		want         Outcome
	}{
		{tPrepare, limited, Retry}, {tPrepare, passing, Retry}, {tPublish, limited, Retry}, {tPublish, passing, Doubtful},
		{tPublish, `400 {"error":{"message":"No","code":190}}`, Rejected}, {tPrepare, `200 {}`, Retry}, {tMe, `200 {}`, Retry},
	} {
		n := newNetwork(t, good())
		n.answers[c.call] = c.answer
		to := threads(n)
		_, err := to.Publish(t.Context(), vault.NewSecret(threadsLong), rendered(t, to))
		var e *Error
		if !errors.As(err, &e) || e.Outcome != c.want {
			t.Errorf("%s on %s: %v", c.answer, c.call, err)
		}
	}
}

func TestThreadsCountsEmojisAsBytes(t *testing.T) {
	item := theItem()
	item.Title = strings.Repeat("🎄 Navidad ✨ ", 60)
	to := threads(newNetwork(t, nil))
	post, err := to.Render(item, "{title} {url}")
	if n := threadsLength(post.Text); err != nil || n > 500 || n < 440 || !strings.HasSuffix(post.Text, item.URL) {
		t.Errorf("%d: %q %v", n, post.Text, err)
	}
	if _, err := to.Render(item, "{url} "+"{url}"+"{title}"); err != nil {
		t.Error(err)
	}
	item.URL = "https://blog.test/" + strings.Repeat("a", 500)
	if _, err := to.Render(item, "{url}"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("a link that does not fit: %v", err)
	}
}

func TestThreadsKeepsATokenThatLasts(t *testing.T) {
	const short, app = "THAAshortsecretsecretsecretsecretsecret", "0123456789abcdefsecret0123456789"
	day := 24 * time.Hour
	for _, c := range []struct {
		written string
		lasts   time.Duration
		want    string
		changes int
	}{
		{threadsLong, 60 * day, threadsLong, 0}, {threadsLong + " " + app, 60 * day, threadsLong, 0},
		{short, time.Hour, "", 0}, {short + " " + app, time.Hour, threadsLong, 1},
		{"", 0, "", 0}, {short + " not-a-secret", time.Hour, "", 0}, {short + " " + app + " x", time.Hour, "", 0}, {"TH|123|" + app, 0, "", 0},
	} {
		n := newNetwork(t, good())
		n.answers[tDebug] = threadsDebug(c.lasts, "threads_basic")
		n.answers[tChange] = `200 {"access_token":"` + threadsLong + `","token_type":"bearer","expires_in":5183944}`
		got, until, err := threads(n).Accept(t.Context(), vault.NewSecret(c.written))
		if (err == nil) != (c.want != "") || got.Reveal() != c.want || n.count(tChange) != c.changes || err == nil && time.Until(until) < 59*day {
			t.Errorf("%q: %q until %s, %v", c.written, got.Reveal(), until, err)
		}
		if err != nil && strings.Contains(err.Error(), "secretsecret") {
			t.Errorf("it shows the credential: %v", err)
		}
	}
	n := newNetwork(t, good())
	n.answers[tDebug] = `200 {"data":{"is_valid":false}}`
	if _, _, err := threads(n).Accept(t.Context(), vault.NewSecret(threadsLong)); err == nil {
		t.Error("it kept a token that is not valid")
	}
}

func TestThreadsRenews(t *testing.T) {
	n := newNetwork(t, map[string]string{tRenew: `200 {"access_token":"` + threadsLong + `2","expires_in":5183944}`})
	got, until, err := threads(n).Renew(t.Context(), vault.NewSecret(threadsLong))
	if err != nil || got.Reveal() != threadsLong+"2" || time.Until(until) < 59*24*time.Hour {
		t.Errorf("%s %v", until, err)
	}
	for answer, want := range map[string]Outcome{`400 {"error":{"message":"Session has expired","code":190}}`: Rejected, `200 {}`: Retry, "cut": Retry} {
		n.answers[tRenew] = answer
		_, _, err := threads(n).Renew(t.Context(), vault.NewSecret(threadsLong))
		var e *Error
		if !errors.As(err, &e) || e.Outcome != want || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", answer, err)
		}
	}
}
