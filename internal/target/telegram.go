package target

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Pepebits/crossbits/internal/recipe"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const TelegramAPI = "https://api.telegram.org"

var (
	telegramToken = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{30,64}$`)
	telegramChat  = regexp.MustCompile(`^(@[A-Za-z][A-Za-z0-9_]{3,31}|-?[0-9]{1,20})$`)
)

// Telegram posts in one chat, usually a channel, as a bot.
type Telegram struct {
	http *safehttp.Client
	api  string
	chat string
}

func NewTelegram(client *safehttp.Client, api, chat string) *Telegram {
	return &Telegram{http: client, api: api, chat: chat}
}

func ValidTelegramToken(token vault.Secret) error {
	if !telegramToken.MatchString(token.Reveal()) {
		return text.Errorf("that does not look like a bot token from @BotFather (123456789:AA…)")
	}
	return nil
}

func ValidTelegramChat(chat string) error {
	if !telegramChat.MatchString(chat) {
		return text.Errorf("the chat must be @channel or a numeric id such as -1001234567890")
	}
	return nil
}

func (t *Telegram) Limits() Limits { return Limits{MaxChars: 4096, PerDay: 20} }

func (t *Telegram) DefaultTemplate() recipe.Template { return "<b>{title}</b>\n\n{url}" }

func (t *Telegram) Render(item source.Item, tpl recipe.Template) (Post, error) {
	out, err := tpl.Render(item, t.Limits().MaxChars, html.EscapeString)
	if err != nil {
		return Post{}, err
	}
	_, err = telegramHTML(out)
	return Post{Text: out, Item: item}, err
}

func (t *Telegram) Preview(post Post) string {
	out, err := telegramHTML(post.Text)
	if err != nil {
		return html.EscapeString(post.Text)
	}
	return out
}

type telegramReply struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int   `json:"retry_after"`
		MigratedTo int64 `json:"migrate_to_chat_id"`
	} `json:"parameters"`
}

func (t *Telegram) call(ctx context.Context, token vault.Secret, method string, params, result any) error {
	// The token goes in the URL, so an odd one could change the path.
	if err := ValidTelegramToken(token); err != nil {
		return &Error{Outcome: Rejected, Err: err}
	}
	body, err := json.Marshal(params)
	if err != nil {
		return &Error{Outcome: Rejected, Err: err}
	}
	res, err := t.http.Do(ctx, safehttp.Request{
		Method: http.MethodPost, URL: t.api + "/bot" + token.Reveal() + "/" + method, Body: body,
		Header: map[string]string{"Content-Type": "application/json"}, MaxBody: 256 << 10,
	})
	if err != nil {
		var he *safehttp.Error
		if errors.As(err, &he) && !he.Sent {
			return &Error{Outcome: Retry, Err: err}
		}
		return &Error{Outcome: Doubtful, Err: err}
	}
	var reply telegramReply
	if err := json.Unmarshal(res.Body, &reply); err != nil {
		return &Error{Outcome: Doubtful, Err: text.Errorf("Telegram answered %s without valid JSON", res.Status)}
	}
	if res.Status == http.StatusOK && reply.OK {
		if err := json.Unmarshal(reply.Result, result); err != nil {
			return &Error{Outcome: Doubtful, Err: text.Errorf("Telegram accepted it but its answer was not understood")}
		}
		return nil
	}
	e := &Error{Outcome: Doubtful, Err: text.Errorf("Telegram answered %s: %s", res.Status, reply.Description)}
	switch {
	case res.Status == http.StatusTooManyRequests:
		e.Outcome, e.After = Retry, time.Duration(reply.Parameters.RetryAfter)*time.Second
	case res.Status >= 400 && res.Status < 500:
		e.Outcome = Rejected
	}
	// A 5xx stays doubtful: the message may have gone out before the error.
	return e
}

func (t *Telegram) Publish(ctx context.Context, cred vault.Secret, post Post) (Result, error) {
	params := map[string]any{"chat_id": t.chat, "text": post.Text, "parse_mode": "HTML"}
	if post.Item.URL != "" {
		params["link_preview_options"] = map[string]any{"url": post.Item.URL, "prefer_large_media": true}
	} else {
		params["link_preview_options"] = map[string]any{"is_disabled": true}
	}
	var msg struct {
		ID   int64 `json:"message_id"`
		Chat struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
		} `json:"chat"`
	}
	if err := t.call(ctx, cred, "sendMessage", params, &msg); err != nil {
		return Result{}, err
	}
	id := strconv.FormatInt(msg.ID, 10)
	r := Result{ID: id}
	if msg.Chat.Username != "" {
		r.URL = "https://t.me/" + msg.Chat.Username + "/" + id
	} else if private, ok := strings.CutPrefix(strconv.FormatInt(msg.Chat.ID, 10), "-100"); ok {
		r.URL = "https://t.me/c/" + private + "/" + id
	}
	return r, nil
}

func (t *Telegram) Check(ctx context.Context, cred vault.Secret) (text.Message, error) {
	var me struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	if err := t.call(ctx, cred, "getMe", map[string]any{}, &me); err != nil {
		return text.Message{}, err
	}
	var chat struct {
		Type  string `json:"type"`
		Title string `json:"title"`
	}
	if err := t.call(ctx, cred, "getChat", map[string]any{"chat_id": t.chat}, &chat); err != nil {
		return text.Message{}, text.Errorf("@%s cannot see the chat %s: %s", me.Username, t.chat, err)
	}
	if chat.Type != "channel" {
		return text.New("@%s can write in %s (%s)", me.Username, t.chat, chat.Type), nil
	}
	var member map[string]any
	if err := t.call(ctx, cred, "getChatMember", map[string]any{"chat_id": t.chat, "user_id": me.ID}, &member); err != nil {
		return text.Message{}, err
	}
	if can, _ := member["can_post_messages"].(bool); !can {
		return text.Message{}, text.Errorf("@%s is not an administrator of %s with permission to post messages", me.Username, t.chat)
	}
	var extra []string
	for _, p := range []string{
		"can_edit_messages", "can_delete_messages", "can_change_info", "can_invite_users", "can_promote_members",
		"can_restrict_members", "can_manage_video_chats", "can_post_stories", "can_edit_stories", "can_delete_stories",
	} {
		if can, _ := member[p].(bool); can {
			extra = append(extra, strings.TrimPrefix(p, "can_"))
		}
	}
	if len(extra) > 0 {
		return text.New("@%s can post in the channel %q. It has permissions it does not need: %s", me.Username, chat.Title, strings.Join(extra, ", ")), nil
	}
	return text.New("@%s can post in the channel %q", me.Username, chat.Title), nil
}
