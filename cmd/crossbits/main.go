// Command crossbits runs the service and the commands that configure it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Pepebits/crossbits/internal/hooks"
	"github.com/Pepebits/crossbits/internal/panel"
	"github.com/Pepebits/crossbits/internal/queue"
	"github.com/Pepebits/crossbits/internal/safehttp"
	"github.com/Pepebits/crossbits/internal/service"
	"github.com/Pepebits/crossbits/internal/store"
	"github.com/Pepebits/crossbits/internal/target"
	"github.com/Pepebits/crossbits/internal/vault"
)

// version is set when the image is built.
var version = "dev"

const usage = `CrossBits publishes on other networks what is new on your blog.

  crossbits serve                         run the service
  crossbits status                        show how everything is going
  crossbits login                         get a link that opens the panel once
  crossbits pause | resume                stop every publication, or let them go on
  crossbits healthcheck                   fail when the service is not working

  crossbits connection add ghost <name> --url https://example.com
  crossbits connection add rss <name> --url https://example.com/feed.xml
  crossbits connection add webhook-in <name> --url https://example.com
  crossbits connection add telegram <name> --chat @channel
  crossbits connection add bluesky <name> --handle @name.bsky.social
  crossbits connection add mastodon <name> --url https://mastodon.social
  crossbits connection add discord <name> --channel '#news'
  crossbits connection add threads <name> --handle @name
  crossbits connection add facebook <name> --page https://www.facebook.com/name
  crossbits connection add slack <name> --channel '#news'
  crossbits connection add teams <name> --channel General
  crossbits connection add webhook-out <name> --url https://example.com/hook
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
		panel: env("CROSSBITS_PANEL", ":8790"), panelURL: env("CROSSBITS_PANEL_URL", "http://127.0.0.1:8790"),
		hooks: env("CROSSBITS_HOOKS", "off"), hooksURL: env("CROSSBITS_HOOKS_URL", "http://127.0.0.1:8791"),
		telegram: target.TelegramAPI, bluesky: target.BlueskyAPI, discord: target.DiscordAPI, threads: target.ThreadsAPI,
		facebook: target.FacebookAPI, slack: target.SlackAPI, tick: 5 * time.Second,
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
	panel        string // the address it listens on, or "off"
	panelURL     string // how a browser reaches it, usually through an SSH tunnel
	hooks        string // the address where incoming webhooks are received, or "off"
	hooksURL     string // how other programs reach it, usually through an HTTPS proxy

	// Only tests change these, to use their fake servers.
	telegram   string
	bluesky    string
	discord    string
	threads    string
	facebook   string
	slack      string
	teams      string
	allowLocal bool
	tick       time.Duration

	store   *store.Store
	service *service.Service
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
		"pause": a.pause(true), "resume": a.pause(false), "login": a.login,
	}
	command := commands[args[0]]
	if command == nil {
		return errUsage
	}
	if a.store, err = store.Open(ctx, a.dir); err != nil {
		return err
	}
	a.service = &service.Service{Store: a.store, TelegramAPI: a.telegram, BlueskyAPI: a.bluesky, DiscordAPI: a.discord, ThreadsAPI: a.threads,
		FacebookAPI: a.facebook, SlackAPI: a.slack, TeamsAPI: a.teams, Vault: a.unlock,
		HTTP: safehttp.New(safehttp.Options{UserAgent: "CrossBits/" + version, AllowLocal: a.allowLocal})}
	if a.hooks != "off" {
		a.service.HooksURL = a.hooksURL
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
	s := *a.service
	s.Vault = func(context.Context) (*vault.Vault, error) { return v, nil }
	stopPanel, err := serveHTTP("panel", a.panel, panel.New(&s, log, version), log)
	if err != nil {
		return err
	}
	defer stopPanel()
	stopHooks, err := serveHTTP("incoming webhooks", a.hooks, hooks.New(&s, log), log)
	if err != nil {
		return err
	}
	defer stopHooks()
	e := &queue.Engine{Store: a.store, Vault: v, Log: log, Now: time.Now, Source: a.service.Source, Target: a.service.Target, Tick: a.tick}
	err = e.Run(ctx)
	log.Info("CrossBits stopped")
	return err
}

// serveHTTP serves on an address until the returned function is called. "off" serves nothing.
func serveHTTP(what, address string, h http.Handler, log *slog.Logger) (func(), error) {
	if address == "off" {
		return func() {}, nil
	}
	l, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	srv := &http.Server{
		Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	go func() {
		if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
			log.Error(what+" stopped", "error", err)
		}
	}()
	log.Info(what+" ready", "address", l.Addr().String())
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}, nil
}

func (a *app) login(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return errUsage
	}
	code, err := a.service.NewLink(ctx)
	if err != nil {
		return err
	}
	// After # the browser keeps the code to itself: it is in no request line and in no log.
	fmt.Fprintf(a.out, "%s/login#%s\n", strings.TrimRight(a.panelURL, "/"), code)
	fmt.Fprintf(a.errOut, "It works once, during the next %d minutes.\n", int(service.LinkLife.Minutes()))
	return nil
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
