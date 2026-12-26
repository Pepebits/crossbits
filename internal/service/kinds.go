package service

import (
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/text"
)

const (
	Ghost    = "ghost"
	Telegram = "telegram"
	Bluesky  = "bluesky"
	Mastodon = "mastodon"
	Discord  = "discord"
)

// Kind is something that can be connected. A new one is a line in Kinds, its case in Target or Source, its
// fields in connection.html and its logo.
type Kind struct {
	ID      string
	Name    string
	Source  bool
	Hint    text.Message
	Flag    string // of the command, for the address
	Example string // of an address
	Secret  string // what the command asks for
	// address checks what a person wrote and returns it as it is saved.
	address func(string) (string, error)
}

var Kinds = []Kind{
	{Ghost, "Ghost", true, text.New("The posts of a blog, through its Content API"), "url", "https://example.com", "Content API key", source.NormalizeURL},
	{Telegram, "Telegram", false, text.New("A channel, a group or a private chat, with a bot"), "chat", "@channel", "Bot token",
		func(s string) (string, error) { return s, target.ValidTelegramChat(s) }},
	{Bluesky, "Bluesky", false, text.New("An account, with an app password"), "handle", "@name.bsky.social", "App password", target.BlueskyAddress},
	{Mastodon, "Mastodon", false, text.New("An account of any server, with an access token"), "url", "https://mastodon.social", "Access token", target.MastodonAddress},
	{Discord, "Discord", false, text.New("A channel of a server, with a webhook"), "channel", "#news", "Webhook URL", target.DiscordAddress},
}

func KindOf(id string) (Kind, error) {
	for _, k := range Kinds {
		if k.ID == id {
			return k, nil
		}
	}
	names := ""
	for i, k := range Kinds {
		if i > 0 {
			names += ", "
		}
		names += k.ID
	}
	return Kind{}, text.Errorf("unknown kind %q: use one of %s", id, names)
}

func IsSource(c store.Connection) bool { return c.Kind == Ghost }

// CanAlert tells where the notices can go. The other networks are public or format the text in their own way.
func CanAlert(c store.Connection) bool { return c.Kind == Telegram }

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
	}
	return nil, text.Errorf("%s is not a target", c.Name)
}
