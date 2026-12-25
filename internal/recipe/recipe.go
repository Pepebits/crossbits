// Package recipe holds what a recipe decides: which items go out and with which text.
package recipe

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
)

// Filter picks items by the slugs of their tags and authors. An empty list does not filter.
type Filter struct {
	Tags        []string `json:"tags,omitempty"`
	ExcludeTags []string `json:"exclude_tags,omitempty"`
	Authors     []string `json:"authors,omitempty"`
}

func (f Filter) Match(item source.Item) bool {
	if hasAny(item.Tags, f.ExcludeTags) {
		return false
	}
	return (len(f.Tags) == 0 || hasAny(item.Tags, f.Tags)) &&
		(len(f.Authors) == 0 || hasAny(item.Authors, f.Authors))
}

func hasAny(terms []source.Term, slugs []string) bool {
	return slices.ContainsFunc(terms, func(t source.Term) bool { return slices.Contains(slugs, t.Slug) })
}

// Template is the text of a post, with {title}, {url}, {excerpt}, {tags} and {author}. It only replaces:
// there are no conditions and no code. The markup around the placeholders is the target's own.
type Template string

var (
	placeholder = regexp.MustCompile(`\{[a-z_]+\}`)
	known       = []string{"{title}", "{url}", "{excerpt}", "{tags}", "{author}"}
)

func (t Template) Validate() error {
	for _, p := range placeholder.FindAllString(string(t), -1) {
		if !slices.Contains(known, p) {
			return text.Errorf("unknown placeholder %s: use %s", p, strings.Join(known, ", "))
		}
	}
	if !strings.Contains(string(t), "{url}") {
		return text.Errorf("the template needs {url}")
	}
	return nil
}

const maxExcerpt = 300

// Render fills the template within max characters. What does not fit is taken from the excerpt first and
// then from the title. The link is never cut. escape protects each value for the target's markup.
func (t Template) Render(item source.Item, max int, escape func(string) string) (string, error) {
	title, excerpt := item.Title, Shorten(item.Excerpt, maxExcerpt)
	fill := func() string {
		author := ""
		if len(item.Authors) > 0 {
			author = item.Authors[0].Name
		}
		// One pass, so a title that contains "{url}" stays as it is.
		return strings.TrimSpace(strings.NewReplacer(
			"{title}", escape(title), "{url}", escape(item.URL), "{excerpt}", escape(excerpt),
			"{tags}", escape(hashtags(item.Tags)), "{author}", escape(author),
		).Replace(string(t)))
	}
	for _, part := range []*string{&excerpt, &title} {
		text := fill()
		for Length(text) > max && *part != "" {
			n := len([]rune(*part))
			*part = Shorten(*part, min(n-1, n-(Length(text)-max)))
			text = fill()
		}
		if Length(text) <= max {
			return text, nil
		}
	}
	return "", text.Errorf("the text does not fit in %s characters", max)
}

// Length counts UTF-16 units, as Telegram does. It is never less than the number of characters.
func Length(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

// Shorten cuts at a word and adds an ellipsis. The result never has more than max characters.
func Shorten(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return ""
	}
	cut := string(r[:max-1])
	if i := strings.LastIndexAny(cut, " \n\t"); i > len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " \n\t.,;:") + "…"
}

var notHashtag = regexp.MustCompile(`[^\p{L}\p{N}_]+`)

func hashtags(tags []source.Term) string {
	var out []string
	for _, t := range tags {
		// Ghost's internal tags start with # and are not meant to be seen.
		if name := notHashtag.ReplaceAllString(t.Name, ""); name != "" && !strings.HasPrefix(t.Name, "#") {
			out = append(out, "#"+name)
		}
	}
	return strings.Join(out, " ")
}
