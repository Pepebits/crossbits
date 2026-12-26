package target

import (
	"context"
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

const SlackAPI = "https://hooks.slack.com"

var (
	slackWebhook = regexp.MustCompile(`^https://hooks\.slack\.com/services/(T[A-Z0-9]{5,20}/B[A-Z0-9]{5,20}/[A-Za-z0-9]{16,64})$`)
	slackEscape  = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	slackPlain   = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
	slackBold    = regexp.MustCompile(`\*([^*\n]+)\*`)
	slackItalic  = regexp.MustCompile(`(^|\s)_([^_\n]+)_`)
)

// Slack posts in one channel through its webhook, whose address is also the credential.
type Slack struct {
	api
	base string
}

func NewSlack(client *safehttp.Client, base string) *Slack {
	return &Slack{api: api{http: client, name: "Slack", describe: func(b []byte) string { return string(b) }}, base: base}
}

func (s *Slack) Limits() Limits { return Limits{MaxChars: 4000, PerDay: 20} }

func (s *Slack) DefaultTemplate() recipe.Template { return "*{title}*\n{url}" }

func (s *Slack) Render(item source.Item, tpl recipe.Template) (Post, error) {
	// Escaped, a title cannot call the whole channel with <!channel>.
	out, err := tpl.Render(item, s.Limits().MaxChars, slackEscape.Replace)
	return Post{Text: out, Item: item}, err
}

// Preview shows bold and italic text. The rest of the markup of Slack stays as it is written.
func (s *Slack) Preview(post Post) string {
	out := plainURL.ReplaceAllString(html.EscapeString(slackPlain.Replace(post.Text)), `<span class="link">$0</span>`)
	return slackItalic.ReplaceAllString(slackBold.ReplaceAllString(out, "<b>$1</b>"), "$1<i>$2</i>")
}

// hook builds the address again from what matters of it, so nothing else of what was written is used.
func (s *Slack) hook(cred vault.Secret) (string, error) {
	m := slackWebhook.FindStringSubmatch(cred.Reveal())
	if m == nil {
		return "", &Error{Outcome: Rejected, Err: text.Errorf("the webhook must look like https://hooks.slack.com/services/…")}
	}
	return s.base + "/services/" + m[1], nil
}

func (s *Slack) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	hook, err := s.hook(cred)
	if err != nil {
		return Result{}, err
	}
	// Slack answers "ok" and does not say where the message is.
	return Result{}, s.do(ctx, safehttp.Request{Method: http.MethodPost, URL: hook, Body: body(map[string]any{"text": post.Text, "unfurl_links": true})}, true, nil)
}

// Check sends a message without text. Slack looks for the webhook first and then refuses the message.
func (s *Slack) Check(ctx context.Context, cred vault.Secret) (text.Message, error) {
	hook, err := s.hook(cred)
	if err != nil {
		return text.Message{}, err
	}
	err = s.do(ctx, safehttp.Request{Method: http.MethodPost, URL: hook, Body: []byte("{}")}, false, nil)
	if err != nil && !s.refused(err, http.StatusBadRequest) {
		return text.Message{}, err
	}
	return text.New("the webhook can post in its channel"), nil
}
