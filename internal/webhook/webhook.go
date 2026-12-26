// Package webhook signs what goes out and checks what comes in, as https://www.standardwebhooks.com says.
package webhook

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/vault"
)

const (
	prefix = "whsec_"
	// Tolerance is how old a signed message can be.
	Tolerance = 5 * time.Minute
)

// NewSecret returns 256 random bits in the form that the libraries of the standard expect.
func NewSecret() vault.Secret {
	b := make([]byte, 32)
	rand.Read(b)
	return vault.NewSecret(prefix + base64.StdEncoding.EncodeToString(b))
}

func sum(key []byte, parts ...string) []byte {
	h := hmac.New(sha256.New, key)
	for _, p := range parts {
		h.Write([]byte(p))
	}
	return h.Sum(nil)
}

func sign(secret vault.Secret, id, timestamp string, body []byte) string {
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret.Reveal(), prefix))
	return "v1," + base64.StdEncoding.EncodeToString(sum(key, id, ".", timestamp, ".", string(body)))
}

// Headers returns the ones that sign a message.
func Headers(secret vault.Secret, id string, now time.Time, body []byte) map[string]string {
	timestamp := strconv.FormatInt(now.Unix(), 10)
	return map[string]string{"webhook-id": id, "webhook-timestamp": timestamp, "webhook-signature": sign(secret, id, timestamp, body)}
}

// Verify tells whether a message comes from somebody with the secret. The sender chooses how to show it: the
// signature of the standard, the one of GitHub, or the secret itself as a bearer token. Only the first one
// has a date, but a repeated message adds nothing: an item is saved once.
func Verify(secret vault.Secret, h http.Header, now time.Time, body []byte) bool {
	if len(secret.Reveal()) < 32 {
		return false
	}
	if signatures := h.Get("webhook-signature"); signatures != "" {
		id, timestamp := h.Get("webhook-id"), h.Get("webhook-timestamp")
		seconds, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil || id == "" || now.Sub(time.Unix(seconds, 0)).Abs() > Tolerance {
			return false
		}
		want := []byte(sign(secret, id, timestamp, body))
		ok := false
		for _, s := range strings.Fields(signatures) {
			ok = hmac.Equal([]byte(s), want) || ok
		}
		return ok
	}
	if signature, found := strings.CutPrefix(h.Get("X-Hub-Signature-256"), "sha256="); found {
		got, err := hex.DecodeString(signature)
		return err == nil && hmac.Equal(got, sum([]byte(secret.Reveal()), string(body)))
	}
	token, found := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	return found && hmac.Equal([]byte(strings.TrimSpace(token)), []byte(secret.Reveal()))
}
