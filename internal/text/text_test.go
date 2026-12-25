package text

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// used finds every text in the source: the calls of this package, the notices and the templates.
func used(t *testing.T) []string {
	t.Helper()
	inGo := regexp.MustCompile("(?:text\\.New|text\\.Errorf|\\.notice)\\((?:ctx, )?(\"(?:[^\"\\\\]|\\\\.)*\")")
	inHTML := regexp.MustCompile(`[{(]t ("(?:[^"\\]|\\.)*")`)
	found := map[string]bool{}
	err := fs.WalkDir(os.DirFS(".."), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") {
			return err
		}
		re := inGo
		if strings.HasSuffix(path, ".html") {
			re = inHTML
		} else if !strings.HasSuffix(path, ".go") {
			return nil
		}
		b, err := os.ReadFile("../" + path)
		if err != nil {
			return err
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			s, err := strconv.Unquote(m[1])
			if err != nil {
				return fmt.Errorf("%s: %s: %w", path, m[1], err)
			}
			found[s] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"pending", "sending", "sent", "dry-run", "doubtful", "failed", "cancelled", "expired"} {
		found[state] = true
	}
	var out []string
	for s := range found {
		if strings.Trim(s, "%s: ") != "" { // "%s: %s" is the same in every language
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func TestEverythingIsTranslated(t *testing.T) {
	verb := regexp.MustCompile(`%(?:\[\d\])?[a-z]`)
	texts := used(t)
	if len(texts) < 150 {
		t.Fatalf("only %d texts were found", len(texts))
	}
	for _, s := range texts {
		es, ok := spanish[s]
		if !ok {
			t.Errorf("not translated: %q", s)
			continue
		}
		if a, b := len(verb.FindAllString(s, -1)), len(verb.FindAllString(es, -1)); a != b {
			t.Errorf("%q takes %d values and its translation %d", s, a, b)
		}
	}
	for s := range spanish {
		if i := sort.SearchStrings(texts, s); i == len(texts) || texts[i] != s {
			t.Errorf("nobody uses the translation of %q", s)
		}
	}
}

func TestMessagesSurviveTheDatabase(t *testing.T) {
	inner := Errorf("the credential was refused")
	err := Errorf("nothing was saved: %s", inner)
	if !errors.Is(err, inner) {
		t.Error("the cause was lost")
	}
	for _, m := range []Message{New("%s cannot be read, so nothing new is published from it: %s", "blog", err), Plain("100% {\"f\":"), {}} {
		got := Decode(m.Encode())
		for _, lang := range []Lang{English, Spanish} {
			if got.In(lang) != m.In(lang) {
				t.Errorf("%q became %q", m.In(lang), got.In(lang))
			}
		}
	}
	if s := Decode("an old notice 100%").In(Spanish); s != "an old notice 100%" {
		t.Error(s)
	}
	if s := ErrorIn(Spanish, fmt.Errorf("x: %w", err)); !strings.Contains(s, "no se ha guardado") {
		t.Error(s)
	}
}
