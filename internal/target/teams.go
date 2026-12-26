package target

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

var (
	teamsHost    = regexp.MustCompile(`^([a-z0-9-]+\.)+(logic\.azure\.com|api\.powerplatform\.com)$`)
	teamsChannel = regexp.MustCompile(`^[^\p{C}]{1,100}$`)
)

// Teams posts in one channel or chat through a webhook of Workflows, whose address is also the credential.
type Teams struct {
	api
	base string // only tests set it, to use their fake server instead of the one of the webhook
}

func NewTeams(client *safehttp.Client, base string) *Teams {
	return &Teams{api: api{http: client, name: "Teams", describe: teamsError}, base: base}
}

func teamsError(b []byte) string {
	var e struct{ Error struct{ Message string } }
	json.Unmarshal(b, &e)
	return e.Error.Message
}

// TeamsAddress takes the name of a channel or a chat. It is only a label: the webhook decides where it goes.
func TeamsAddress(name string) (string, error) {
	if !teamsChannel.MatchString(name) {
		return "", text.Errorf("write the name of the channel or the chat")
	}
	return name, nil
}

func (t *Teams) Limits() Limits { return Limits{MaxChars: 5000, PerDay: 20} }

func (t *Teams) DefaultTemplate() recipe.Template { return "**{title}**\n\n{url}" }

func (t *Teams) Render(item source.Item, tpl recipe.Template) (Post, error) {
	out, err := tpl.Render(item, t.Limits().MaxChars, escapeMarkdown(item.URL))
	return Post{Text: out, Item: item}, err
}

func (t *Teams) Preview(post Post) string { return previewMarkdown(post.Text) }

func (t *Teams) hook(cred vault.Secret) (string, error) {
	u, err := url.Parse(cred.Reveal())
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || !teamsHost.MatchString(u.Hostname()) || u.Port() != "" && u.Port() != "443" ||
		!strings.Contains(u.Path, "/workflows/") || u.Query().Get("sig") == "" {
		return "", &Error{Outcome: Rejected, Err: text.Errorf("that is not the webhook of a Teams workflow that anyone can call. It ends in &sig=…")}
	}
	if t.base != "" {
		return t.base + u.RequestURI(), nil
	}
	return u.String(), nil
}

// card is the only thing that a workflow takes. Teams does not make links by itself inside one.
func (t *Teams) card(post Post) map[string]any {
	content := []map[string]any{}
	if strings.HasPrefix(post.Item.Image, "https://") {
		content = append(content, map[string]any{"type": "Image", "url": post.Item.Image, "altText": ""})
	}
	content = append(content, map[string]any{"type": "TextBlock", "text": teamsLinks(post.Text, post.Item.URL), "wrap": true})
	return map[string]any{"type": "message", "attachments": []map[string]any{{
		"contentType": "application/vnd.microsoft.card.adaptive", "contentUrl": nil,
		"content": map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.2", "body": content},
	}}}
}

// teamsLinks turns the address of the item into a link, unless the template already did.
func teamsLinks(s, link string) string {
	if link == "" {
		return s
	}
	target := strings.NewReplacer("(", "%28", ")", "%29").Replace(link)
	parts := strings.Split(s, link)
	out := parts[0]
	for _, next := range parts[1:] {
		if strings.HasSuffix(out, "](") {
			out += target + next
		} else {
			out += "[" + discordMarks.ReplaceAllString(link, `\$0`) + "](" + target + ")" + next
		}
	}
	return out
}

// Publish ends when the workflow takes the message. What the workflow does next is not known here.
func (t *Teams) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	hook, err := t.hook(cred)
	if err != nil {
		return Result{}, err
	}
	return Result{}, t.do(ctx, safehttp.Request{Method: http.MethodPost, URL: hook, Body: body(t.card(post))}, true, nil)
}

// Check only looks whether somebody answers there, because any message would run the workflow.
func (t *Teams) Check(ctx context.Context, cred vault.Secret) (text.Message, error) {
	hook, err := t.hook(cred)
	if err != nil {
		return text.Message{}, err
	}
	u, _ := url.Parse(hook)
	if _, err := t.http.Do(ctx, safehttp.Request{Method: http.MethodHead, URL: u.Scheme + "://" + u.Host + "/", MaxBody: 1 << 10}); err != nil {
		return text.Message{}, err
	}
	return text.New("%s answers. The first real test is the first delivery", t.name), nil
}
