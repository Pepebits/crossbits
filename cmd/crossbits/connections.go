package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/store"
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
		kind, err := service.KindOf(c.Kind)
		if err != nil {
			return err
		}
		if kind.Secret == "" && !kind.Generated {
			return fmt.Errorf("%s has no credential", c.Name)
		}
		secret, err := a.askSecret(kind)
		if err != nil {
			return err
		}
		found, err := a.service.ReplaceSecret(ctx, c, secret)
		if err != nil {
			return err
		}
		fmt.Fprintln(a.out, "It works:", found)
		fmt.Fprintln(a.out, "Replaced.")
		a.showSecret(kind, c, secret)
		return nil
	case "remove":
		if err := a.store.RemoveConnection(ctx, c.ID); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Removed.")
		if k, err := service.KindOf(c.Kind); err == nil && k.Secret != "" {
			fmt.Fprintln(a.out, "Its credential is still valid: revoke it where you made it.")
		}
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
	if len(args) == 0 {
		return errUsage
	}
	kind, err := service.KindOf(args[0])
	if err != nil {
		return err
	}
	var address string
	pos, err := flags(args, 2, func(fs *flag.FlagSet) { fs.StringVar(&address, kind.Flag, "", "") })
	if err != nil {
		return err
	}
	if address == "" {
		return fmt.Errorf("a %s connection needs --%s '%s'", kind.Name, kind.Flag, kind.Example)
	}
	c, err := a.service.NewConnection(ctx, kind.ID, pos[1], address)
	if err != nil {
		return err
	}
	if _, err := a.unlock(ctx); err != nil {
		return err
	}
	secret, err := a.askSecret(kind)
	if err != nil {
		return err
	}
	found, err := a.service.AddConnection(ctx, c, secret)
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, "It works:", found)
	fmt.Fprintf(a.out, "Saved as %s.\n", c.Name)
	a.showSecret(kind, c, secret)
	return nil
}

// showSecret gives the one that CrossBits made, the only time it is seen.
func (a *app) showSecret(kind service.Kind, c store.Connection, secret vault.Secret) {
	if !kind.Generated {
		return
	}
	if url := a.service.HookURL(c); url != "" {
		fmt.Fprintf(a.out, "\nSend a POST with JSON to:  %s\n", url)
	} else if kind.Source {
		fmt.Fprintln(a.out, "\nIncoming webhooks are off: set CROSSBITS_HOOKS to turn them on.")
	}
	fmt.Fprintf(a.out, "Secret, not shown again:   %s\n", secret.Reveal())
}

func (a *app) askSecret(kind service.Kind) (vault.Secret, error) {
	switch {
	case kind.Generated:
		return service.NewSecret(), nil
	case kind.Secret == "":
		return vault.NewSecret(""), nil
	}
	return a.readSecret(kind.Secret + ": ")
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
	if !service.CanAlert(c) {
		return errors.New("the notices can only go to a Telegram chat")
	}
	if err := queue.SetAlerts(ctx, a.store, &c); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "New notices go to %s (%s) too. Use a private chat: they are not for your readers.\n", c.Name, c.Address)
	return nil
}
