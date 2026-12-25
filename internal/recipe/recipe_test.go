package recipe

import (
	"html"
	"strings"
	"testing"

	"github.com/Pepebits/crossbits/internal/source"
)

var item = source.Item{
	Title: "A <b> & {url}", URL: "https://blog.test/a/?x=1&y=2", Excerpt: "Some text",
	Tags:    []source.Term{{Slug: "news", Name: "Big News"}, {Slug: "hash-internal", Name: "#internal"}},
	Authors: []source.Term{{Slug: "dani", Name: "Dani"}},
}

func TestFilter(t *testing.T) {
	for _, c := range []struct {
		f    Filter
		want bool
	}{
		{Filter{}, true},
		{Filter{Tags: []string{"news"}}, true},
		{Filter{Tags: []string{"other", "news"}}, true},
		{Filter{Tags: []string{"other"}}, false},
		{Filter{ExcludeTags: []string{"hash-internal"}}, false},
		{Filter{Tags: []string{"news"}, ExcludeTags: []string{"news"}}, false},
		{Filter{Authors: []string{"dani"}}, true},
		{Filter{Authors: []string{"ana"}}, false},
	} {
		if c.f.Match(item) != c.want {
			t.Errorf("%+v = %v", c.f, !c.want)
		}
	}
}

func TestRender(t *testing.T) {
	got, err := Template("<b>{title}</b>\n{tags} {author}\n{excerpt}\n{url}").Render(item, 4096, html.EscapeString)
	want := "<b>A &lt;b&gt; &amp; {url}</b>\n#BigNews Dani\nSome text\nhttps://blog.test/a/?x=1&amp;y=2"
	if err != nil || got != want {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestRenderFits(t *testing.T) {
	long := item
	long.Title, long.Excerpt = strings.Repeat("🎄 title & ", 80), strings.Repeat("word ", 400)
	for _, max := range []int{60, 280, 1024, 4096} {
		got, err := Template("<b>{title}</b>\n{excerpt}\n{url}").Render(long, max, html.EscapeString)
		if err != nil || Length(got) > max || !strings.HasSuffix(got, html.EscapeString(item.URL)) {
			t.Errorf("%d: %d %q %v", max, Length(got), got, err)
		}
	}
	if _, err := Template("{url}").Render(long, 10, html.EscapeString); err == nil {
		t.Error("a link that does not fit was cut")
	}
}

func TestShorten(t *testing.T) {
	for _, c := range []struct {
		in   string
		max  int
		want string
	}{{"short", 5, "short"}, {"two words", 6, "two…"}, {"ñandú corredor", 9, "ñandú…"}, {"abc", 1, ""}, {"abc", -4, ""}, {"abcdef", 4, "abc…"}} {
		if got := Shorten(c.in, c.max); got != c.want {
			t.Errorf("Shorten(%q, %d) = %q", c.in, c.max, got)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := Template("{title} {url}").Validate(); err != nil {
		t.Error(err)
	}
	for _, bad := range []Template{"{title}", "{url} {titel}", ""} {
		if bad.Validate() == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
