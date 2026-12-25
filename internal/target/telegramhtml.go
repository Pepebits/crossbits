package target

import (
	"html"
	"regexp"
	"slices"
	"strings"

	"github.com/Pepebits/crossbits/internal/text"
)

// The tags of https://core.telegram.org/bots/api#html-style that a template can use, and how each one looks
// in a preview.
var telegramTags = map[string]string{
	"b": "b", "strong": "b", "i": "i", "em": "i", "u": "u", "ins": "u", "s": "s", "strike": "s", "del": "s",
	"code": "code", "pre": "pre", "blockquote": "blockquote", "tg-spoiler": "span", "span": "span", "tg-emoji": "span", "a": "a",
}

var (
	telegramTag  = regexp.MustCompile(`^<(/?)([a-z-]+)((?:\s+[a-z-]+(?:="[^"<>]*")?)*)\s*>`)
	telegramHref = regexp.MustCompile(`^\s+href="((?:https?|tg)://[^"]+)"$`)
	plainURL     = regexp.MustCompile(`https?://[^\s<]+`)

	telegramAttrs = map[string]*regexp.Regexp{
		"a": telegramHref, "span": regexp.MustCompile(`^\s+class="tg-spoiler"$`), "blockquote": regexp.MustCompile(`^(\s+expandable)?$`),
		"code": regexp.MustCompile(`^(\s+class="language-[a-z0-9+#-]+")?$`), "tg-emoji": regexp.MustCompile(`^\s+emoji-id="[0-9]+"$`),
	}
	noAttrs = regexp.MustCompile(`^$`)
)

// telegramHTML checks a text as Telegram does and returns it as HTML that is safe to show: only known tags
// come out, without their attributes, and everything else is escaped. Links are not real ones.
func telegramHTML(s string) (string, error) {
	var out strings.Builder
	var open []string
	for s != "" {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			i = len(s)
		}
		run := html.EscapeString(html.UnescapeString(s[:i]))
		if !slices.Contains(open, "a") {
			run = plainURL.ReplaceAllString(run, `<span class="link">$0</span>`)
		}
		out.WriteString(run)
		if s = s[i:]; s == "" {
			break
		}
		m := telegramTag.FindStringSubmatch(s)
		if m == nil {
			return "", text.Errorf("a < that is not a tag must be written &lt;")
		}
		s = s[len(m[0]):]
		name, shown := m[2], telegramTags[m[2]]
		if shown == "" {
			return "", text.Errorf("Telegram does not accept the tag <%s>", name)
		}
		if m[1] == "/" {
			if len(open) == 0 || open[len(open)-1] != name || m[3] != "" {
				return "", text.Errorf("the tag </%s> closes nothing", name)
			}
			open = open[:len(open)-1]
			if name == "a" {
				shown = "span"
			}
			out.WriteString("</" + shown + ">")
			continue
		}
		attrs := telegramAttrs[name]
		if attrs == nil {
			attrs = noAttrs
		}
		if !attrs.MatchString(m[3]) {
			return "", text.Errorf("the tag <%s> has attributes that Telegram does not accept", name)
		}
		open = append(open, name)
		switch name {
		case "a":
			out.WriteString(`<span class="link">`)
		case "span", "tg-spoiler":
			out.WriteString(`<span class="spoiler">`)
		default:
			out.WriteString("<" + shown + ">")
		}
	}
	if len(open) > 0 {
		return "", text.Errorf("the tag <%s> is not closed", open[len(open)-1])
	}
	return out.String(), nil
}
