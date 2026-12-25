package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/vault"
)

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
	c, err := a.service.Connection(ctx, args[1])
	if err != nil {
		return err
	}
	switch args[0] {
	case "check":
		found, err := a.service.CheckConnection(ctx, c)
		if err != nil {
			return err
		}
		fmt.Fprintln(a.out, "It works:", found)
		return nil
	case "secret":
		if _, err := a.unlock(ctx); err != nil {
			return err
		}
		secret, err := a.askSecret(c.Kind)
		if err != nil {
			return err
		}
		found, err := a.service.ReplaceSecret(ctx, c, secret)
		if err != nil {
			return err
		}
		fmt.Fprintln(a.out, "It works:", found)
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
	if _, err := a.unlock(ctx); err != nil {
		return err
	}
	a.table("NAME\tKIND\tADDRESS\tCREDENTIAL", func(row func(...any)) {
		for _, c := range connections {
			row(c.Name, c.Kind, c.Address, a.service.Hint(ctx, c))
		}
	})
	return nil
}

func (a *app) connectionAdd(ctx context.Context, args []string) error {
	var url, chat string
	pos, err := flags(args, 2, func(fs *flag.FlagSet) {
		fs.StringVar(&url, "url", "", "")
		fs.StringVar(&chat, "chat", "", "")
	})
	if err != nil {
		return err
	}
	address := url
	switch pos[0] {
	case service.Ghost:
		if url == "" || chat != "" {
			return errors.New("a Ghost connection needs --url https://example.com")
		}
	case service.Telegram:
		if chat == "" || url != "" {
			return errors.New("a Telegram connection needs --chat @channel or --chat -1001234567890")
		}
		address = chat
	}
	c, err := a.service.NewConnection(ctx, pos[0], pos[1], address)
	if err != nil {
		return err
	}
	if _, err := a.unlock(ctx); err != nil {
		return err
	}
	secret, err := a.askSecret(c.Kind)
	if err != nil {
		return err
	}
	found, err := a.service.AddConnection(ctx, c, secret)
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, "It works:", found)
	fmt.Fprintf(a.out, "Saved as %s.\n", c.Name)
	return nil
}

func (a *app) askSecret(kind string) (vault.Secret, error) {
	if kind == service.Ghost {
		return a.readSecret("Content API key: ")
	}
	return a.readSecret("Bot token: ")
}

func (a *app) alerts(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errUsage
	}
	if args[0] == "off" {
		return queue.SetAlerts(ctx, a.store, nil)
	}
	c, err := a.service.Connection(ctx, args[0])
	if err != nil {
		return err
	}
	if _, err := a.service.Target(c); err != nil {
		return err
	}
	if err := queue.SetAlerts(ctx, a.store, &c); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "New notices go to %s (%s) too. Use a private chat: they are not for your readers.\n", c.Name, c.Address)
	return nil
}
