package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"regexp"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/vault"
)

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

func checkName(name string) error {
	if !validName.MatchString(name) {
		return errors.New("a name has up to 40 characters: a-z, 0-9, - and _")
	}
	return nil
}

// find gives a clear error for a connection that does not exist.
func (a *app) find(ctx context.Context, name string) (store.Connection, error) {
	c, err := a.store.Connection(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return c, fmt.Errorf("there is no connection called %q", name)
	}
	return c, err
}

func (a *app) connection(ctx context.Context, args []string) error {
	if len(args) == 1 && args[0] == "list" {
		return a.connectionList(ctx)
	}
	if len(args) < 2 {
		return errUsage
	}
	if args[0] == "add" {
		return a.connectionAdd(ctx, args[1:])
	}
	if len(args) != 2 {
		return errUsage
	}
	c, err := a.find(ctx, args[1])
	if err != nil {
		return err
	}
	switch args[0] {
	case "check":
		v, err := a.unlock(ctx)
		if err != nil {
			return err
		}
		secret, err := c.Secret(v)
		if err != nil {
			return err
		}
		return a.checkConnection(ctx, c, secret)
	case "secret":
		v, err := a.unlock(ctx)
		if err != nil {
			return err
		}
		secret, err := a.askSecret(c.Kind)
		if err != nil {
			return err
		}
		if err := a.checkConnection(ctx, c, secret); err != nil {
			return fmt.Errorf("nothing was changed: %w", err)
		}
		if err := a.store.SetSecret(ctx, v, c, secret); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Replaced.")
		return nil
	case "remove":
		if err := a.store.RemoveConnection(ctx, c.ID); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Removed. Its credential is still valid: revoke it where you made it.")
		return nil
	}
	return errUsage
}

func (a *app) connectionList(ctx context.Context) error {
	connections, err := a.store.Connections(ctx)
	if err != nil {
		return err
	}
	v, err := a.unlock(ctx)
	if err != nil {
		return err
	}
	a.table("NAME\tKIND\tADDRESS\tCREDENTIAL", func(row func(...any)) {
		for _, c := range connections {
			hint := "cannot be opened"
			if secret, err := c.Secret(v); err == nil {
				hint = secret.Hint()
			}
			row(c.Name, c.Kind, c.Address, hint)
		}
	})
	return nil
}

func (a *app) connectionAdd(ctx context.Context, args []string) error {
	var address, chat string
	pos, err := flags(args, 2, func(fs *flag.FlagSet) {
		fs.StringVar(&address, "url", "", "")
		fs.StringVar(&chat, "chat", "", "")
	})
	if err != nil {
		return err
	}
	c := store.Connection{Kind: pos[0], Name: pos[1]}
	if err := checkName(c.Name); err != nil {
		return err
	}
	switch c.Kind {
	case kindGhost:
		if address == "" || chat != "" {
			return errors.New("a Ghost connection needs --url https://example.com")
		}
		if c.Address, err = source.NormalizeURL(address); err != nil {
			return err
		}
	case kindTelegram:
		if chat == "" || address != "" {
			return errors.New("a Telegram connection needs --chat @channel or --chat -1001234567890")
		}
		if err := target.ValidTelegramChat(chat); err != nil {
			return err
		}
		c.Address = chat
	default:
		return fmt.Errorf("unknown kind %q: use %s or %s", c.Kind, kindGhost, kindTelegram)
	}
	if _, err := a.store.Connection(ctx, c.Name); err == nil {
		return store.ErrExists
	}
	v, err := a.unlock(ctx)
	if err != nil {
		return err
	}
	secret, err := a.askSecret(c.Kind)
	if err != nil {
		return err
	}
	if err := a.checkConnection(ctx, c, secret); err != nil {
		return fmt.Errorf("nothing was saved: %w", err)
	}
	if err := a.store.AddConnection(ctx, v, c, secret); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Saved as %s.\n", c.Name)
	return nil
}

func (a *app) askSecret(kind string) (vault.Secret, error) {
	prompt, check := "Bot token: ", target.ValidTelegramToken
	if kind == kindGhost {
		prompt, check = "Content API key: ", source.ValidGhostKey
	}
	secret, err := a.readSecret(prompt)
	if err != nil {
		return secret, err
	}
	return secret, check(secret)
}

func (a *app) checkConnection(ctx context.Context, c store.Connection, secret vault.Secret) error {
	var found string
	if c.Kind == kindGhost {
		src, err := a.newSource(c, secret)
		if err != nil {
			return err
		}
		if found, err = src.Check(ctx); err != nil {
			return err
		}
	} else {
		tgt, err := a.newTarget(c)
		if err != nil {
			return err
		}
		if found, err = tgt.Check(ctx, secret); err != nil {
			return err
		}
	}
	fmt.Fprintln(a.out, "It works:", found)
	return nil
}

func (a *app) alerts(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errUsage
	}
	if args[0] == "off" {
		return queue.SetAlerts(ctx, a.store, nil)
	}
	c, err := a.find(ctx, args[0])
	if err != nil {
		return err
	}
	if _, err := a.newTarget(c); err != nil {
		return err
	}
	if err := queue.SetAlerts(ctx, a.store, &c); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "New notices go to %s (%s) too. Use a private chat: they are not for your readers.\n", c.Name, c.Address)
	return nil
}
