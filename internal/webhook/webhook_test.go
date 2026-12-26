package webhook

import (
	"encoding/hex"
	"net/http"
	"testing"
	"time"

	"github.com/Pepebits/crossbits/internal/vault"
)

func header(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestVerify(t *testing.T) {
	// The example of the specification of Standard Webhooks.
	secret, body, now := vault.NewSecret("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"), []byte(`{"test": 2432232314}`), time.Unix(1614265330, 0)
	const id, ts, good = "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	// The one of GitHub's documentation.
	if s := hex.EncodeToString(sum([]byte("It's a Secret to Everybody"), "Hello, World!")); s != "757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17" {
		t.Errorf("GitHub: %s", s)
	}
	hub := "sha256=" + hex.EncodeToString(sum([]byte(secret.Reveal()), string(body)))
	for _, c := range []struct {
		name string
		h    http.Header
		at   time.Time
		want bool
	}{
		{"standard", header("webhook-id", id, "webhook-timestamp", ts, "webhook-signature", good), now, true},
		{"one of several", header("webhook-id", id, "webhook-timestamp", ts, "webhook-signature", "v1,x v2,y "+good), now.Add(4 * time.Minute), true},
		{"old", header("webhook-id", id, "webhook-timestamp", ts, "webhook-signature", good), now.Add(6 * time.Minute), false},
		{"future", header("webhook-id", id, "webhook-timestamp", ts, "webhook-signature", good), now.Add(-6 * time.Minute), false},
		{"another id", header("webhook-id", "msg_x", "webhook-timestamp", ts, "webhook-signature", good), now, false},
		{"another date", header("webhook-id", id, "webhook-timestamp", "1614265331", "webhook-signature", good), now, false},
		{"no date", header("webhook-id", id, "webhook-signature", good), now, false},
		{"bad signature with a good token", header("webhook-signature", "v1,x", "Authorization", "Bearer "+secret.Reveal()), now, false},
		{"github", header("X-Hub-Signature-256", hub), now, true},
		{"github, wrong", header("X-Hub-Signature-256", "sha256=00"), now, false},
		{"github, empty", header("X-Hub-Signature-256", "sha256="), now, false},
		{"token", header("Authorization", "Bearer "+secret.Reveal()), now, true},
		{"wrong token", header("Authorization", "Bearer whsec_"), now, false},
		{"empty token", header("Authorization", "Bearer "), now, false},
		{"nothing", header(), now, false},
	} {
		if got := Verify(secret, c.h, c.at, body); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if Verify(vault.NewSecret(""), header("Authorization", "Bearer "), now, body) {
		t.Error("an empty secret opens the door")
	}
	own := NewSecret()
	h := http.Header{}
	for k, v := range Headers(own, "a", now, body) {
		h.Set(k, v)
	}
	if !Verify(own, h, now, body) || Verify(own, h, now, []byte("other")) || Verify(NewSecret(), h, now, body) {
		t.Error("our own signature")
	}
}
