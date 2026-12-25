// Command crossbits runs the service and the commands that configure it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/source"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/vault"
)

// version is set when the image is built.
var version = "dev"

const usage = `CrossBits publishes on other networks what is new on your blog.

  crossbits serve                         run the service
  crossbits status                        show how everything is going
  crossbits healthcheck                   fail when the service is not working

  crossbits connection add ghost <name> --url https://example.com
  crossbits connection add telegram <name> --chat @channel
  crossbits connection list
  crossbits connection check <name>       test it without publishing anything
  crossbits connection secret <name>      replace its credential
  crossbits connection remove <name>
        Credentials are typed without showing them, or read from standard input.

  crossbits recipe add <name> --from <source> --to <target>[,<target>]
        [--delay 10m] [--template TEXT] [--tag a,b] [--exclude-tag c] [--author d] [--dry-run]
  crossbits recipe list
  crossbits recipe set <name> [--delay 10m] [--template TEXT] [--mode live|dry-run]
  crossbits recipe pause <name>
  crossbits recipe resume <name> [--send-pending | --discard-pending]
  crossbits recipe remove <name>

  crossbits test <recipe>                 show the latest item as each target would get it
  crossbits deliver <recipe> --latest | --post <id or slug> [--now]
                                          publish one item that already existed
  crossbits deliveries [--limit 20]       what was published and what waits
  crossbits cancel <id>                   stop one that waits
  crossbits retry <id> [--not-published]  publish again one that ended without being published
  crossbits mark-sent <id>                a doubtful one was published after all

  crossbits alerts <target> | off         send the notices to a chat too
  crossbits key rotate                    encrypt with a new master key, read from standard input
  crossbits backup > file.db              write a copy of the database
  crossbits version
`

func main() {
	syscall.Umask(0o077)
	ctx, stop := signalContext()
	defer stop()
	a := &app{
		out: os.Stdout, errOut: os.Stderr, in: os.Stdin,
		dir: env("CROSSBITS_DATA", "/data"), keyFile: env("CROSSBITS_KEY_FILE", "/run/secrets/crossbits_key"),
		telegram: target.TelegramAPI, tick: 5 * time.Second,
	}
	os.Exit(a.main(ctx, os.Args[1:]))
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

type app struct {
	out, errOut  io.Writer
	in           *os.File
	dir, keyFile string

	// Only tests change these, to use their fake servers.
	telegram   string
	allowLocal bool
	tick       time.Duration

	http  *safehttp.Client
	store *store.Store
}

var errUsage = errors.New("usage")

func (a *app) main(ctx context.Context, args []string) int {
	err := a.run(ctx, args)
	if a.store != nil {
		a.store.Close()
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprint(a.errOut, usage)
		return 2
	default:
		fmt.Fprintln(a.errOut, "crossbits:", err)
		return 1
	}
}

func (a *app) run(ctx context.Context, args []string) (err error) {
	if len(args) == 0 {
		return errUsage
	}
	a.http = safehttp.New(safehttp.Options{UserAgent: "CrossBits/" + version, AllowLocal: a.allowLocal})
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(a.out, usage)
		return nil
	case "version":
		fmt.Fprintln(a.out, version)
		return nil
	}
	commands := map[string]func(context.Context, []string) error{
		"serve": a.serve, "status": a.status, "healthcheck": a.healthcheck, "connection": a.connection,
		"recipe": a.recipe, "test": a.test, "deliver": a.deliver, "deliveries": a.deliveries, "cancel": a.cancel,
		"retry": a.retry, "mark-sent": a.markSent, "alerts": a.alerts, "key": a.key, "backup": a.backup,
	}
	command := commands[args[0]]
	if command == nil {
		return errUsage
	}
	if a.store, err = store.Open(ctx, a.dir); err != nil {
		return err
	}
	return command(ctx, args[1:])
}

// unlock loads the master key and checks that it is the one of this database.
func (a *app) unlock(ctx context.Context) (*vault.Vault, error) {
	v, err := vault.LoadKeyFile(a.keyFile)
	if err != nil {
		return nil, err
	}
	return v, a.store.Unlock(ctx, v)
}

const (
	kindGhost    = "ghost"
	kindTelegram = "telegram"
)

func (a *app) newSource(c store.Connection, secret vault.Secret) (source.Source, error) {
	if c.Kind != kindGhost {
		return nil, fmt.Errorf("%s is not a source", c.Name)
	}
	return source.NewGhost(a.http, c.Address, secret), nil
}

func (a *app) newTarget(c store.Connection) (target.Target, error) {
	if c.Kind != kindTelegram {
		return nil, fmt.Errorf("%s is not a target", c.Name)
	}
	return target.NewTelegram(a.http, a.telegram, c.Address), nil
}

func (a *app) serve(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return errUsage
	}
	// The service needs little memory. This makes the collector return it instead of keeping it.
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(24 << 20)
	unlock, err := lock(filepath.Join(a.dir, "crossbits.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	v, err := a.unlock(ctx)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(a.errOut, nil))
	log.Info("CrossBits started", "version", version)
	e := &queue.Engine{Store: a.store, Vault: v, Log: log, Now: time.Now, Source: a.newSource, Target: a.newTarget, Tick: a.tick}
	err = e.Run(ctx)
	log.Info("CrossBits stopped")
	return err
}

// lock stops a second service on the same data. The system releases it when the process ends, however it ends.
func lock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("the service is already running on this data folder")
	}
	return func() { f.Close() }, nil
}

func (a *app) healthcheck(ctx context.Context, _ []string) error {
	beat, err := queue.LastBeat(ctx, a.store)
	if err != nil {
		return err
	}
	if age := time.Since(beat); age > 5*time.Minute {
		return errors.New("the service has shown no activity for more than 5 minutes")
	}
	return nil
}

func (a *app) backup(ctx context.Context, _ []string) error {
	if f, ok := a.out.(*os.File); ok && isTerminal(f) {
		return errors.New("send the output to a file: crossbits backup > crossbits-backup.db")
	}
	dir, err := os.MkdirTemp(a.dir, "backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "copy.db")
	if err := a.store.Backup(ctx, path); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(a.out, f)
	return err
}

func (a *app) key(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] != "rotate" {
		return errUsage
	}
	old, err := a.unlock(ctx)
	if err != nil {
		return err
	}
	secret, err := a.readSecret("New master key (openssl rand -base64 32): ")
	if err != nil {
		return err
	}
	v, err := vault.FromBase64(secret.Reveal())
	if err != nil {
		return fmt.Errorf("new master key: %w", err)
	}
	n, err := a.store.Rotate(ctx, old, v)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "%d credentials encrypted with the new key. Put it in the key file now and restart the service.\n", n)
	return nil
}

// readSecret asks for a credential without showing it, or reads it from a pipe or a file.
func (a *app) readSecret(prompt string) (vault.Secret, error) {
	var raw string
	if isTerminal(a.in) {
		fmt.Fprint(a.errOut, prompt)
		line, err := readHidden(a.in)
		fmt.Fprintln(a.errOut)
		if err != nil {
			return vault.Secret{}, err
		}
		raw = line
	} else {
		b, err := io.ReadAll(io.LimitReader(a.in, 8<<10))
		if err != nil {
			return vault.Secret{}, err
		}
		raw = string(b)
	}
	if raw = strings.TrimSpace(raw); raw == "" {
		return vault.Secret{}, errors.New("no credential was given: use `docker exec -it` to type it, or -i to send it from a file")
	}
	return vault.NewSecret(raw), nil
}

// flags parses the options that follow the positional arguments.
func flags(args []string, positional int, define func(*flag.FlagSet)) ([]string, error) {
	if len(args) < positional {
		return nil, errUsage
	}
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	define(fs)
	if err := fs.Parse(args[positional:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, errUsage
		}
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return args[:positional], nil
}

func (a *app) table(header string, rows func(row func(...any))) {
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, header)
	rows(func(cells ...any) {
		for i, c := range cells {
			if i > 0 {
				fmt.Fprint(w, "\t")
			}
			fmt.Fprint(w, c)
		}
		fmt.Fprintln(w)
	})
	w.Flush()
}

func date(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}
