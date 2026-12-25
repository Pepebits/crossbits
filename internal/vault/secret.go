// Package vault keeps credentials: the Secret type, which never prints itself, and the encryption at rest.
package vault

import "log/slog"

const redacted = "***"

// Secret holds a credential in memory. Every way of printing or encoding it gives "***". The value sits
// behind a function because fmt reads unexported fields without calling String: a plain string field would
// leak from a struct that embeds a Secret.
type Secret struct {
	reveal func() string
}

func NewSecret(value string) Secret {
	return Secret{reveal: func() string { return value }}
}

// Reveal returns the credential. Call it only where the value leaves for its own service.
func (s Secret) Reveal() string {
	if s.reveal == nil {
		return ""
	}
	return s.reveal()
}

// Hint returns the last 4 characters, to tell which credential is stored without showing it.
func (s Secret) Hint() string {
	v := s.Reveal()
	if len(v) < 12 {
		return "…"
	}
	return "…" + v[len(v)-4:]
}

func (s Secret) String() string               { return redacted }
func (s Secret) GoString() string             { return redacted }
func (s Secret) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (s Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
