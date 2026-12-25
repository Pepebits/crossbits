package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"time"
)

const (
	LinkLife    = 5 * time.Minute
	SessionLife = 12 * time.Hour
)

// newCode returns 256 random bits and their hash. Only the hash is saved, so a copy of the database does
// not open the panel.
func newCode() (string, []byte) {
	b := make([]byte, 32)
	rand.Read(b)
	code := base64.RawURLEncoding.EncodeToString(b)
	return code, hash(code)
}

func hash(code string) []byte {
	h := sha256.Sum256([]byte(code))
	return h[:]
}

// NewLink returns a code that opens the panel once.
func (s *Service) NewLink(ctx context.Context) (string, error) {
	code, h := newCode()
	return code, s.Store.AddLink(ctx, h, time.Now().Add(LinkLife))
}

// Login trades the code of a link for a session.
func (s *Service) Login(ctx context.Context, code string) (session string, ok bool, err error) {
	session, h := newCode()
	now := time.Now()
	ok, err = s.Store.UseLink(ctx, hash(code), h, now, now.Add(SessionLife))
	return session, ok, err
}

func (s *Service) ValidSession(ctx context.Context, session string) (bool, error) {
	if session == "" {
		return false, nil
	}
	return s.Store.ValidSession(ctx, hash(session), time.Now())
}

func (s *Service) Logout(ctx context.Context, session string) error {
	return s.Store.EndSession(ctx, hash(session))
}
