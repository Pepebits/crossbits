package service

import (
	"strings"
	"testing"
)

func TestShortNames(t *testing.T) {
	for _, c := range [][3]string{
		{Ghost, "https://www.example.com", "example"}, {Ghost, "https://blog.example.co.uk/x", "example"}, {Mastodon, "https://mastodon.social", "mastodon"},
		{RSS, "https://github.com/a/b/releases.atom", "github"}, {Ghost, "http://127.0.0.1:80", "ghost"}, {Ghost, "http://localhost", "ghost"},
		{Telegram, "@Mi_Canal", "mi-canal"}, {Telegram, "-1001234567890", "telegram"}, {Discord, "#anuncios ñ", "anuncios-n"}, {Discord, "#новости", "discord"},
		{Discord, strings.Repeat("a", 60), strings.Repeat("a", 34)},
	} {
		k, err := KindOf(c[0])
		if err != nil {
			t.Fatal(err)
		}
		if got := shortName(k, c[1]); got != c[2] {
			t.Errorf("%s: %q, want %q", c[1], got, c[2])
		}
	}
}
