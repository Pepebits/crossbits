package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Pepebits/crossbits/internal/vault"
)

var ctx = context.Background()

const token = "123456789:AAsecretsecretsecretsecretsecret"

func newVault(t *testing.T, fill byte) *vault.Vault {
	t.Helper()
	v, err := vault.FromBase64(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestCredentialsAtRest(t *testing.T) {
	dir := t.TempDir()
	s, v := open(t, dir), newVault(t, 1)
	if err := s.Unlock(ctx, v); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		if err := s.AddConnection(ctx, v, Connection{Name: name, Kind: "telegram", Address: "@a"}, vault.NewSecret(token)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddConnection(ctx, v, Connection{Name: "one", Kind: "telegram"}, vault.NewSecret(token)); !errors.Is(err, ErrExists) {
		t.Fatalf("a repeated name: %v", err)
	}

	// Neither the database, nor its log, nor a backup holds the credential.
	backup := filepath.Join(dir, "backup.db")
	if err := s.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(files) < 3 {
		t.Fatalf("files: %v", files)
	}
	for _, f := range files {
		if b, err := os.ReadFile(f); err != nil || bytes.Contains(b, []byte("secretsecret")) {
			t.Errorf("%s holds the credential (%v)", f, err)
		}
	}

	// A sealed credential copied to another row does not open.
	if _, err := s.db.Exec("UPDATE connections SET secret = (SELECT secret FROM connections WHERE name = 'one') WHERE name = 'two'"); err != nil {
		t.Fatal(err)
	}
	two, err := s.Connection(ctx, "two")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := two.Secret(v); !errors.Is(err, vault.ErrWrongKey) {
		t.Errorf("a copied credential opened: %v", err)
	}
}

func TestRotate(t *testing.T) {
	s, old, next := open(t, t.TempDir()), newVault(t, 1), newVault(t, 2)
	if err := s.Unlock(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := s.AddConnection(ctx, old, Connection{Name: "one", Kind: "telegram"}, vault.NewSecret(token)); err != nil {
		t.Fatal(err)
	}
	if err := s.Unlock(ctx, next); !errors.Is(err, vault.ErrWrongKey) {
		t.Fatalf("another key was accepted: %v", err)
	}
	if n, err := s.Rotate(ctx, old, next); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	c, _ := s.Connection(ctx, "one")
	if got, err := c.Secret(next); err != nil || got.Reveal() != token {
		t.Fatal(err)
	}
	if err := errors.Join(s.Unlock(ctx, next)); err != nil {
		t.Fatal(err)
	}
	if s.Unlock(ctx, old) == nil {
		t.Fatal("the old key still works")
	}
}

func TestANewerDatabaseIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(ctx, dir); err == nil {
		t.Fatal("it was opened")
	}
}
