package target

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"strings"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const DiscordAPI = "https://discord.com/api/v10"

var (
	discordWebhook = regexp.MustCompile(`^https://(?:(?:ptb|canary)\.)?discord(?:app)?\.com/api(?:/v[0-9]+)?/webhooks/([0-9]{15,21})/([A-Za-z0-9_-]{40,100})$`)
	discordChannel = regexp.MustCompile(`^#[^\s#@]{1,100}$`)
	discordMarks   = regexp.MustCompile("[\\\\*_~`|<>\\[\\]]|^#")
)

// Discord posts in one channel through its webhook, whose address is also the credential.
type Discord struct {
	api
	base string
}

func NewDiscord(client *safehttp.Client, base string) *Discord {
	return &Discord{api: api{http: client, name: "Discord", describe: discordError}, base: base}
}

func discordError(b []byte) string {
	var e struct{ Message string }
	json.Unmarshal(b, &e)
	return e.Message
}

// DiscordAddress returns the name of a channel. It is only a label: the webhook decides where it goes.
func DiscordAddress(channel string) (string, error) {
	channel = "#" + strings.TrimPrefix(channel, "#")
	if !discordChannel.MatchString(channel) {
		return "", text.Errorf("the channel must look like #news")
	}
	return channel, nil
}

func (d *Discord) Limits() Limits { return Limits{MaxChars: 2000, PerDay: 20} }

func (d *Discord) DefaultTemplate() recipe.Template { return "**{title}**\n{url}" }

func (d *Discord) Render(item source.Item, tpl recipe.Template) (Post, error) {
	out, err := tpl.Render(item, d.Limits().MaxChars, escapeMarkdown(item.URL))
	return Post{Text: out, Item: item}, err
}

// escapeMarkdown protects a value from being taken for markup, except the link.
func escapeMarkdown(link string) func(string) string {
	return func(s string) string {
		if s == link {
			return s
		}
		return discordMarks.ReplaceAllString(s, `\$0`)
	}
}

var (
	discordEscaped = regexp.MustCompile("\\\\([\\\\*_~`|<>\\[\\]#])")
	discordBold    = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	discordItalic  = regexp.MustCompile(`\*([^*]+)\*`)
)

func (d *Discord) Preview(post Post) string { return previewMarkdown(post.Text) }

// previewMarkdown shows bold and italic text. The rest of the markup stays as it is written.
func previewMarkdown(s string) string {
	// What was escaped waits as a private character, so it is not taken for markup.
	const base = '\uE000'
	s = discordEscaped.ReplaceAllStringFunc(s, func(m string) string { return string(base + rune(m[1])) })
	s = plainURL.ReplaceAllString(html.EscapeString(s), `<span class="link">$0</span>`)
	s = discordItalic.ReplaceAllString(discordBold.ReplaceAllString(s, "<b>$1</b>"), "<i>$1</i>")
	var out strings.Builder
	for _, r := range s {
		if r > base && r < base+128 {
			out.WriteString(html.EscapeString(string(r - base)))
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// hook builds the address again from its two parts, so nothing else of what was written is used.
func (d *Discord) hook(cred vault.Secret) (string, error) {
	m := discordWebhook.FindStringSubmatch(cred.Reveal())
	if m == nil {
		return "", &Error{Outcome: Rejected, Err: text.Errorf("the webhook must look like https://discord.com/api/webhooks/…")}
	}
	return d.base + "/webhooks/" + m[1] + "/" + m[2], nil
}

type discordHook struct {
	Name  string `json:"name"`
	Guild string `json:"guild_id"`
}

func (d *Discord) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	hook, err := d.hook(cred)
	if err != nil {
		return Result{}, err
	}
	var info discordHook // its server is part of the link to the message
	if err := d.do(ctx, safehttp.Request{Method: http.MethodGet, URL: hook}, false, &info); err != nil {
		return Result{}, err
	}
	var made struct {
		ID      string `json:"id"`
		Channel string `json:"channel_id"`
	}
	err = d.do(ctx, safehttp.Request{Method: http.MethodPost, URL: hook + "?wait=true", Body: body(map[string]any{
		"content": post.Text, "allowed_mentions": map[string]any{"parse": []string{}},
	})}, true, &made)
	if err != nil {
		return Result{}, err
	}
	r := Result{ID: made.ID}
	if info.Guild != "" && made.Channel != "" {
		r.URL = "https://discord.com/channels/" + info.Guild + "/" + made.Channel + "/" + made.ID
	}
	return r, nil
}

func (d *Discord) Check(ctx context.Context, cred vault.Secret) (text.Message, error) {
	hook, err := d.hook(cred)
	if err != nil {
		return text.Message{}, err
	}
	var info discordHook
	if err := d.do(ctx, safehttp.Request{Method: http.MethodGet, URL: hook}, false, &info); err != nil {
		return text.Message{}, err
	}
	return text.New("the webhook %q can post in its channel", info.Name), nil
}
