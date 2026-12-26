<p align="center"><img src="docs/banner.png" alt="CrossBits" width="720"></p>

CrossBits watches a Ghost blog and posts what is new to Telegram, Bluesky, Mastodon and Discord. LinkedIn comes later. One Go binary, one SQLite file, one small Docker image that you host yourself.

> **Status:** from Ghost to Telegram, Bluesky, Mastodon and Discord, with a panel. Only Telegram has been used with a real account so far. LinkedIn is next in [the plan](PLAN.md) (in Spanish). There is no published image yet.

## What it does

- **Reads the blog every 2 minutes** through Ghost's Content API. The blog does not need to reach CrossBits. Ghost sends each webhook once and never again, so a webhook alone would lose posts.
- **Waits a margin, 10 minutes by default.** Before publishing it reads the post again: a corrected title goes out corrected, and a post you unpublish does not go out.
- **Publishes once.** The database allows one delivery per post and target. If the connection drops in the middle of a request, the delivery is *doubtful*: CrossBits tells you and does not repeat it.
- **Stops by itself.** More than 3 posts in an hour pause the recipe, and nothing older than 48 hours is published. What the blog had before the recipe does not count as new.
- **Dry run.** A recipe can write in the log what it would publish, without publishing it.
- **A panel in English and Spanish**, reached only through an SSH tunnel, without a password: connections, recipes with a live preview, what waits, the history and a general pause.
- **Encrypted credentials**, with AES-256-GCM and a key that is not in the database nor in its backups.

## Start

You need Docker, a Content API key from Ghost (Settings, Integrations, Add custom integration) and the credential of at least one network:

| Network | Credential | Longest text |
|---|---|---|
| Telegram | A bot made with [@BotFather](https://t.me/BotFather), administrator of the channel with only the permission to post messages | 4096 |
| Bluesky | An app password (Settings, Privacy and security, App passwords), without access to direct messages. Only accounts hosted by Bluesky | 300 |
| Mastodon | An access token of an application of yours (Preferences, Development) with only `profile` and `write:statuses` | 500 |
| Discord | The URL of a webhook of the channel (Integrations, Webhooks) | 2000 |

Create the master key and keep a copy in your password manager. Without it the stored credentials cannot be read.

```bash
mkdir -p secrets && (umask 077 && openssl rand -base64 32 > secrets/crossbits_key)
```

On a Linux server the container's user has to be able to read it:

```bash
sudo chown 65532:65532 secrets/crossbits_key
```

```bash
docker compose up -d --build
```

Now open the panel, or use the commands below.

## The panel

It listens on `127.0.0.1` of the server and nowhere else. From your computer, open a tunnel and leave it running:

```bash
ssh -N -L 8790:127.0.0.1:8790 user@server
```

Ask for a link. It works once, during 5 minutes, and opens a session of 12 hours:

```bash
ssh user@server docker exec crossbits crossbits login
```

On your own computer there is no tunnel: `docker exec crossbits crossbits login` is enough. If you use another local port, set `CROSSBITS_PANEL_URL`. `CROSSBITS_PANEL=off` turns the panel off.

## With commands

Connect the blog and the channel. Each command asks for the credential without showing it, and tests it before saving it.

```bash
docker exec -it crossbits crossbits connection add ghost blog --url https://example.com
```

```bash
docker exec -it crossbits crossbits connection add telegram channel --chat @channel
# docker exec -it crossbits crossbits connection add bluesky sky --handle @name.bsky.social
# docker exec -it crossbits crossbits connection add mastodon masto --url https://mastodon.social
# docker exec -it crossbits crossbits connection add discord community --channel '#news'
```

Join them with a recipe. Without `--dry-run` it is live from this moment.

```bash
docker exec crossbits crossbits recipe add blog-to-channel --from blog --to channel --dry-run
```

```bash
docker exec crossbits crossbits test blog-to-channel
```

## Commands

Run them with `docker exec crossbits crossbits <command>`. `crossbits help` lists them all.

| Command | What it does |
|---|---|
| `status` | When the service last worked, the recipes, what waits and the last notices |
| `deliveries` | What was published, with its link, and what was not, with the reason |
| `login` | A link that opens the panel once |
| `pause`, `resume` | Stops every publication, or lets them go on |
| `cancel <id>` | Stops a post during its margin |
| `deliver <recipe> --latest` | Publishes a post that already existed. `--post <slug>` picks another, `--now` skips the margin |
| `recipe set <name> --mode live` | Goes from dry run to live. Also `--delay` and `--template` |
| `recipe pause <name>`, `recipe resume <name>` | Stops and starts a recipe |
| `retry <id>`, `mark-sent <id>` | Settle a delivery that failed or is doubtful |
| `alerts <target>` | Sends the notices to a Telegram chat too. Use a private one |
| `backup > file.db` | Writes a copy of the database while the service runs |

### Templates

The text uses `{title}`, `{url}`, `{excerpt}`, `{tags}` and `{author}`. Telegram takes its [HTML](https://core.telegram.org/bots/api#html-style), Discord `**bold**` and `*italic*`, and the others only text. `\n` is a new line. This is the default one for Telegram:

```
<b>{title}</b>\n\n{url}
```

If a text is too long, the excerpt is cut first and then the title. The link is never cut.

`--tag`, `--exclude-tag` and `--author` pick posts by slug. An internal Ghost tag such as `#no-social` has the slug `hash-no-social`.

### A doubtful delivery

It means that CrossBits sent the request and never learned the result: the connection dropped, the network answered with a server error, or the process was killed at that moment. Look at the channel, then run `mark-sent <id>` if the post is there or `retry <id> --not-published` if it is not. On Bluesky, `retry` looks for the post first, so it never goes out twice. Mastodon does the same during the first hour. `docker stop` and `docker restart` do not cause it, because the service finishes the request first.

## Security

- The image holds the program and the HTTPS certificates: no shell, no package manager. It runs without privileges on a read-only file system, and the only port is the panel's, on `127.0.0.1`.
- The panel has no password to steal. Its links and sessions are random, and only their hashes are saved. It refuses requests from other sites, from other local ports and with another host name.
- Every request goes through one client that only allows HTTPS, refuses private addresses, follows no redirect and limits the size of the answer.
- A post is only published if its link belongs to the blog.
- Credentials are never printed. `connection list` shows their last 4 characters.
- Whoever has `root` on the server can read the master key. Encryption protects a leaked database or backup, not a taken server.

To change the master key, encrypt with the new one, put it in place and restart:

```bash
(umask 077 && openssl rand -base64 32 > secrets/new_key)
```

```bash
docker exec -i crossbits crossbits key rotate < secrets/new_key
```

```bash
sudo tee secrets/crossbits_key < secrets/new_key > /dev/null && rm secrets/new_key && docker restart crossbits
```

## Development

Go is not needed on your machine:

```bash
docker run --rm -v "$PWD:/src" -w /src golang:1.27-alpine go test -buildvcs=false ./...
```

The tests use a fake Ghost and fake networks, and kill a real process at each step of the queue. The only direct dependency is [`modernc.org/sqlite`](https://pkg.go.dev/modernc.org/sqlite). A new network is one file in `internal/target` that implements `Target`, a line in `internal/service/kinds.go`, its form and its logo. To look at the panel with invented data, see `cmd/crossbits/demo_test.go`. Every text has its Spanish version in `internal/text/es.go`, and a test fails if one is missing.
