package service

import (
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/text"
	"github.com/Pepebits/crossbits/internal/vault"
)

const (
	Ghost      = "ghost"
	RSS        = "rss"
	WebhookIn  = "webhook-in"
	Telegram   = "telegram"
	Bluesky    = "bluesky"
	Mastodon   = "mastodon"
	Discord    = "discord"
	Threads    = "threads"
	Facebook   = "facebook"
	Slack      = "slack"
	Teams      = "teams"
	WebhookOut = "webhook-out"
)

// Kind is something that can be connected. A new one is an entry in Kinds, its case in Target or Source, its
// fields in connection.html and its logo.
type Kind struct {
	ID      string
	Name    string
	Source  bool
	Hint    text.Message
	Flag    string // of the command, for the address
	Example string // of an address
	Page    string // where its credential is made, when it is the same for everybody
	// Secret is what the command asks for. It is empty when a person has nothing to write: either there is no
	// credential or, with Generated, CrossBits makes it and the other side copies it.
	Secret    string
	Generated bool
	Renews    bool // its credential expires and CrossBits renews it
	// address checks what a person wrote and returns it as it is saved.
	address func(string) (string, error)
}

var Kinds = []Kind{
	{ID: Ghost, Name: "Ghost", Source: true, Hint: text.New("The posts of a blog, through its Content API"),
		Flag: "url", Example: "https://example.com", Secret: "Content API key", address: source.NormalizeURL},
	{ID: RSS, Name: "RSS", Source: true, Hint: text.New("Any blog, podcast, YouTube channel or GitHub project with RSS or Atom"),
		Flag: "url", Example: "https://example.com/feed.xml", address: source.FeedURL},
	{ID: WebhookIn, Name: "Webhook", Source: true, Hint: text.New("Any program that can send a title and a link"),
		Flag: "url", Example: "https://example.com", Generated: true, address: source.NormalizeURL},
	{ID: Telegram, Name: "Telegram", Hint: text.New("A channel, a group or a private chat, with a bot"),
		Flag: "chat", Example: "@channel", Page: "https://t.me/BotFather", Secret: "Bot token", address: func(s string) (string, error) { return s, target.ValidTelegramChat(s) }},
	{ID: Bluesky, Name: "Bluesky", Hint: text.New("An account, with an app password"),
		Flag: "handle", Example: "@name.bsky.social", Page: "https://bsky.app/settings/app-passwords", Secret: "App password", address: target.BlueskyAddress},
	{ID: Mastodon, Name: "Mastodon", Hint: text.New("An account of any server, with an access token"),
		Flag: "url", Example: "https://mastodon.social", Secret: "Access token", address: target.MastodonAddress},
	{ID: Discord, Name: "Discord", Hint: text.New("A channel of a server, with a webhook"),
		Flag: "channel", Example: "#news", Secret: "Webhook URL", address: target.DiscordAddress},
	{ID: Threads, Name: "Threads", Hint: text.New("An account, with a token of a Meta app of yours"),
		Flag: "handle", Example: "@name", Page: "https://developers.facebook.com/apps/", Secret: "Access token (if it lasts an hour, add a space and the secret of the Threads app)", Renews: true, address: target.ThreadsAddress},
	{ID: Facebook, Name: "Facebook", Hint: text.New("A page, with a token of a Meta app of yours"),
		Flag: "page", Example: "https://www.facebook.com/name", Page: "https://developers.facebook.com/tools/explorer/", Secret: "Access token, a space and the secret of the app", address: target.FacebookAddress},
	{ID: Slack, Name: "Slack", Hint: text.New("A channel of a workspace, with a webhook"),
		Flag: "channel", Example: "#news", Page: "https://api.slack.com/apps", Secret: "Webhook URL", address: target.DiscordAddress},
	{ID: Teams, Name: "Teams", Hint: text.New("A channel or a chat, with a webhook of Workflows"),
		Flag: "channel", Example: "General", Secret: "Webhook URL", address: target.TeamsAddress},
	{ID: WebhookOut, Name: "Webhook", Hint: text.New("n8n, Zapier or any program that takes a POST"),
		Flag: "url", Example: "https://example.com/hook", Generated: true, address: source.FeedURL},
}

func KindOf(id string) (Kind, error) {
	names := ""
	for i, k := range Kinds {
		if k.ID == id {
			return k, nil
		}
		if i > 0 {
			names += ", "
		}
		names += k.ID
	}
	return Kind{}, text.Errorf("unknown kind %q: use one of %s", id, names)
}

func IsSource(c store.Connection) bool {
	k, err := KindOf(c.Kind)
	return err == nil && k.Source
}

// CanAlert tells where the notices can go. The other networks are public or format the text in their own way.
func CanAlert(c store.Connection) bool { return c.Kind == Telegram }

func (s *Service) Source(c store.Connection, secret vault.Secret) (source.Source, error) {
	switch c.Kind {
	case Ghost:
		return source.NewGhost(s.HTTP, c.Address, secret), nil
	case RSS:
		return source.NewFeed(s.HTTP, c.Address), nil
	case WebhookIn:
		return &inbox{store: s.Store, id: c.ID, site: c.Address}, nil
	}
	return nil, text.Errorf("%s is not a source", c.Name)
}

func (s *Service) Target(c store.Connection) (target.Target, error) {
	switch c.Kind {
	case Telegram:
		return target.NewTelegram(s.HTTP, s.TelegramAPI, c.Address), nil
	case Bluesky:
		return target.NewBluesky(s.HTTP, s.BlueskyAPI, c.Address), nil
	case Mastodon:
		return target.NewMastodon(s.HTTP, c.Address), nil
	case Discord:
		return target.NewDiscord(s.HTTP, s.DiscordAPI), nil
	case Threads:
		return target.NewThreads(s.HTTP, s.ThreadsAPI, c.Address), nil
	case Facebook:
		return target.NewFacebook(s.HTTP, s.FacebookAPI, c.Address), nil
	case Slack:
		return target.NewSlack(s.HTTP, s.SlackAPI), nil
	case Teams:
		return target.NewTeams(s.HTTP, s.TeamsAPI), nil
	case WebhookOut:
		return target.NewWebhook(s.HTTP, c.Address), nil
	}
	return nil, text.Errorf("%s is not a target", c.Name)
}
