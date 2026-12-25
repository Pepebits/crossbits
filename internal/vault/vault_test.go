package vault

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const token = "123456789:AAsecretsecretsecretsecretsecret"

func newVault(t *testing.T, fill byte) *Vault {
	t.Helper()
	v, err := FromBase64(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSecretNeverPrintsItself(t *testing.T) {
	s := NewSecret(token)
	type hidden struct {
		name   string
		secret Secret // unexported: fmt does not call its methods
	}
	type shown struct{ Secret Secret }
	var out bytes.Buffer
	for _, v := range []any{s, &s, hidden{"x", s}, &hidden{"x", s}, shown{s}, []Secret{s}, map[string]Secret{"a": s}} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			fmt.Fprintf(&out, format, v)
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(b)
		slog.New(slog.NewTextHandler(&out, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "v", v)
	}
	fmt.Fprint(&out, fmt.Errorf("failed with %v", s))
	for _, leak := range []string{"secretsecret", fmt.Sprintf("%x", "secretsecret")} {
		if strings.Contains(out.String(), leak) {
			t.Fatalf("the secret was printed: %s", out.String())
		}
	}
	if s.Reveal() != token || s.Hint() != "…cret" {
		t.Fatal("Reveal or Hint are wrong")
	}
	if NewSecret("short").Hint() != "…" {
		t.Fatal("the hint of a short secret shows too much")
	}
}

func TestSealAndOpen(t *testing.T) {
	v := newVault(t, 1)
	sealed := v.Seal("connection/1/telegram", NewSecret(token))
	if bytes.Contains(sealed, []byte("secret")) {
		t.Fatal("the sealed value holds the plain one")
	}
	if bytes.Equal(sealed, v.Seal("connection/1/telegram", NewSecret(token))) {
		t.Fatal("two sealed values are equal: the nonce repeats")
	}
	got, err := v.Open("connection/1/telegram", sealed)
	if err != nil || got.Reveal() != token {
		t.Fatalf("Open = %v, %v", got, err)
	}
	if _, err := v.Open("connection/2/telegram", sealed); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("a value copied to another connection opened: %v", err)
	}
	if _, err := newVault(t, 2).Open("connection/1/telegram", sealed); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("another key opened it: %v", err)
	}
	for i := range sealed {
		bad := bytes.Clone(sealed)
		bad[i] ^= 1
		if _, err := v.Open("connection/1/telegram", bad); err == nil {
			t.Fatalf("a value changed at byte %d opened", i)
		}
	}
	if _, err := v.Open("connection/1/telegram", nil); err == nil {
		t.Fatal("an empty value opened")
	}
}

func TestBadMasterKeys(t *testing.T) {
	for _, k := range []string{"", "short", "not base64 !!", base64.StdEncoding.EncodeToString(make([]byte, 16))} {
		_, err := FromBase64(k)
		if err == nil {
			t.Fatalf("%q was accepted", k)
		}
		if k != "" && strings.Contains(err.Error(), k) {
			t.Fatal("the error shows the key")
		}
	}
	if _, err := LoadKeyFile(t.TempDir() + "/none"); err == nil {
		t.Fatal("a missing file was accepted")
	}
}
