package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	keySize       = 32
	formatVersion = 1
	checkContext  = "key-check"
	checkValue    = "crossbits"
)

var ErrWrongKey = errors.New("the master key is not the one that encrypted this value")

// Vault seals values with AES-256-GCM. Each value is bound to a context, such as the connection it belongs
// to, so a sealed value copied to another row does not open.
type Vault struct {
	aead cipher.AEAD
}

// LoadKeyFile reads the master key: 32 random bytes in base64, as `openssl rand -base64 32` writes them.
func LoadKeyFile(path string) (*Vault, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the master key: %w", err)
	}
	v, err := FromBase64(string(raw))
	if err != nil {
		return nil, fmt.Errorf("master key in %s: %w", path, err)
	}
	return v, nil
}

func FromBase64(encoded string) (*Vault, error) {
	// The decoding error is not returned: it would quote part of the key's position and adds nothing.
	master, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(master) != keySize {
		return nil, errors.New("must be 32 random bytes in base64 (openssl rand -base64 32)")
	}
	key, err := hkdf.Key(sha256.New, master, nil, "crossbits/v1/credentials", keySize)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead}, nil
}

// Seal returns version || nonce || ciphertext.
func (v *Vault) Seal(context string, s Secret) []byte {
	out := make([]byte, 1+v.aead.NonceSize())
	out[0] = formatVersion
	rand.Read(out[1:]) // never fails: crypto/rand ends the program instead
	return v.aead.Seal(out, out[1:], []byte(s.Reveal()), []byte(context))
}

func (v *Vault) Open(context string, sealed []byte) (Secret, error) {
	n := 1 + v.aead.NonceSize()
	if len(sealed) < n || sealed[0] != formatVersion {
		return Secret{}, errors.New("not a sealed value")
	}
	plain, err := v.aead.Open(nil, sealed[1:n], sealed[n:], []byte(context))
	if err != nil {
		return Secret{}, ErrWrongKey
	}
	return NewSecret(string(plain)), nil
}

// NewCheck returns a sealed constant that tells later whether a key is the right one for a database.
func (v *Vault) NewCheck() []byte { return v.Seal(checkContext, NewSecret(checkValue)) }

func (v *Vault) Check(sealed []byte) error {
	s, err := v.Open(checkContext, sealed)
	if err != nil {
		return err
	}
	if s.Reveal() != checkValue {
		return ErrWrongKey
	}
	return nil
}
