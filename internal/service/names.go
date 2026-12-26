package service

import (
	"context"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/text"
)

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

func checkName(name string) error {
	if !validName.MatchString(name) {
		return text.Errorf("a name has up to 40 characters: a-z, 0-9, - and _")
	}
	return nil
}

// FieldError says which field of a form has the problem.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string         { return e.Err.Error() }
func (e *FieldError) Unwrap() error         { return e.Err }
func (e *FieldError) Message() text.Message { return text.Of(e.Err) }

func in(field string, err error) error {
	if err == nil {
		return nil
	}
	return &FieldError{field, err}
}

var plainSlug = regexp.MustCompile(`^[a-z0-9_-]+$`)

// Slug turns what a person writes into a name: "Mi canal" is mi-canal. A valid one stays as it is.
func Slug(s string) string {
	if s = strings.TrimSpace(s); plainSlug.MatchString(s) {
		return s
	}
	return source.NewTerm(s).Slug
}

// slugs reads a list of tags or authors, by slug or by name. Ghost writes the # of an internal tag as hash-.
func slugs(list string) (out []string) {
	for _, s := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		s = strings.TrimSpace(s)
		internal := strings.HasPrefix(s, "#")
		if s = Slug(strings.TrimPrefix(s, "#")); s == "" {
			continue
		}
		if internal {
			s = "hash-" + s
		}
		out = append(out, s)
	}
	return out
}

// shortName is what a person would call an address: the site without its ending, or the channel.
func shortName(k Kind, address string) string {
	name := address
	if k.Flag == "url" {
		name = ""
		if u, err := url.Parse(address); err == nil && net.ParseIP(u.Hostname()) == nil {
			parts := strings.Split(u.Hostname(), ".")
			if i := len(parts) - 2; i >= 0 {
				if i > 0 && len(parts[i]) <= 3 { // example.co.uk
					i--
				}
				name = parts[i]
			}
		}
	}
	if name = Slug(name); len(name) > 34 {
		name = strings.Trim(name[:34], "-")
	}
	if checkName(name) != nil {
		return k.ID
	}
	return name
}

// free returns the name, or the first one with a number that nobody has.
func free(name string, used func(string) error) (string, error) {
	for n := 1; ; n++ {
		try := name
		if n > 1 {
			try += "-" + strconv.Itoa(n)
		}
		err := used(try)
		if errors.Is(err, store.ErrNotFound) {
			return try, nil
		}
		if err != nil {
			return "", err
		}
	}
}

// RecipeName is the one of a recipe that nobody named.
func (s *Service) RecipeName(ctx context.Context, f RecipeForm) (string, error) {
	if f.From == "" || len(f.To) == 0 {
		return "recipe", nil // the form has a worse problem
	}
	name := f.From + "-" + f.To[0]
	if len(name) > 36 {
		name = name[:36]
	}
	return free(name, func(n string) error { _, err := s.Store.Recipe(ctx, n); return err })
}

// Rename changes only what a person calls a connection. Its recipes and its credential stay.
func (s *Service) Rename(ctx context.Context, c store.Connection, name string) error {
	if name == c.Name {
		return nil
	}
	if err := checkName(name); err != nil {
		return in("name", err)
	}
	err := s.Store.RenameConnection(ctx, c.ID, name)
	if errors.Is(err, store.ErrExists) {
		return in("name", err)
	}
	return err
}
