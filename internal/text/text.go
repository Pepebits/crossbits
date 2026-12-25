// Package text lets a message be saved once and read in any language. The English format is the key of its
// translation, and a message can hold others, such as an error inside a notice.
package text

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type Lang string

const (
	English Lang = "en"
	Spanish Lang = "es"
)

var catalog = map[Lang]map[string]string{Spanish: spanish}

// Message is a format, with only %s and %q, and its arguments: each one a string or another Message.
type Message struct {
	Format string `json:"f"`
	Args   []any  `json:"a,omitempty"`
}

func New(format string, args ...any) Message {
	m := Message{Format: format}
	for _, a := range args {
		switch v := a.(type) {
		case Message:
			m.Args = append(m.Args, v)
		case error:
			m.Args = append(m.Args, Of(v))
		default:
			m.Args = append(m.Args, fmt.Sprint(v))
		}
	}
	return m
}

// Plain is a message that is the same in every language.
func Plain(s string) Message {
	if s == "" {
		return Message{}
	}
	return New("%s", s)
}

// Of returns the message of an error. One without a Message of its own stays in English.
func Of(err error) Message {
	if e, ok := err.(interface{ Message() Message }); ok {
		return e.Message()
	}
	return Plain(err.Error())
}

func (m Message) In(lang Lang) string {
	format := m.Format
	if t, ok := catalog[lang][format]; ok {
		format = t
	}
	if len(m.Args) == 0 {
		return strings.ReplaceAll(format, "%%", "%")
	}
	args := make([]any, len(m.Args))
	for i, a := range m.Args {
		if inner, ok := a.(Message); ok {
			a = inner.In(lang)
		}
		args[i] = a
	}
	return fmt.Sprintf(format, args...)
}

func (m Message) String() string { return m.In(English) }

func (m Message) IsZero() bool { return m.Format == "" }

// Encode and Decode are how a message is kept in the database.
func (m Message) Encode() string {
	if m.IsZero() {
		return ""
	}
	b, err := json.Marshal(m)
	if err != nil {
		return m.String()
	}
	return string(b)
}

// Decode also takes the plain texts that the first versions saved.
func Decode(s string) Message {
	var m Message
	if !strings.HasPrefix(s, `{"f":`) || json.Unmarshal([]byte(s), &m) != nil {
		return Plain(s)
	}
	return m
}

func (m *Message) UnmarshalJSON(b []byte) error {
	var raw struct {
		F string            `json:"f"`
		A []json.RawMessage `json:"a"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	m.Format, m.Args = raw.F, nil
	for _, a := range raw.A {
		var s string
		if json.Unmarshal(a, &s) == nil {
			m.Args = append(m.Args, s)
			continue
		}
		var inner Message
		if err := json.Unmarshal(a, &inner); err != nil {
			return err
		}
		m.Args = append(m.Args, inner)
	}
	return nil
}

// Error is an error that can be read in any language.
type Error struct {
	message Message
	wrapped []error
}

// Errorf wraps every error among its arguments. Use %s for them.
func Errorf(format string, args ...any) error {
	e := &Error{message: New(format, args...)}
	for _, a := range args {
		if err, ok := a.(error); ok {
			e.wrapped = append(e.wrapped, err)
		}
	}
	return e
}

func (e *Error) Error() string    { return e.message.String() }
func (e *Error) Message() Message { return e.message }
func (e *Error) Unwrap() []error  { return e.wrapped }

// ErrorIn gives any error in a language. Errors joined with errors.Join are given one per line.
func ErrorIn(lang Lang, err error) string {
	if e, ok := err.(interface{ Message() Message }); ok {
		return e.Message().In(lang)
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var lines []string
		for _, e := range joined.Unwrap() {
			lines = append(lines, ErrorIn(lang, e))
		}
		return strings.Join(lines, "\n")
	}
	var e *Error
	if errors.As(err, &e) {
		return e.message.In(lang)
	}
	return err.Error()
}
