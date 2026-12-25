<p align="center"><img src="docs/banner.png" alt="CrossBits" width="720"></p>

CrossBits watches a Ghost blog and posts what is new to Telegram. LinkedIn and other networks come later. One Go binary, one SQLite file, one small Docker image that you host yourself.

> **Status:** phase 1 of [the plan](PLAN.md) (in Spanish): from Ghost to Telegram, configured with commands. There is no panel and no published image yet.

## What it does

- **Reads the blog every 2 minutes** through Ghost's Content API. It opens no port. Ghost sends each webhook once and never again, so a webhook alone would lose posts.
- **Waits a margin, 10 minutes by default.** Before publishing it reads the post again: a corrected title goes out corrected, and a post you unpublish does not go out.
- **Publishes once.** The database allows one delivery per post and target. If the connection drops in the middle of a request, the delivery is *doubtful*: CrossBits tells you and does not repeat it.
- **Stops by itself.** More than 3 posts in an hour pause the recipe, and nothing older than 48 hours is published. What the blog had before the recipe does not count as new.
- **Dry run.** A recipe can write in the log what it would publish, without publishing it.
- **Encrypted credentials**, with AES-256-GCM and a key that is not in the database nor in its backups.

## Start

You need Docker, a Telegram bot made with [@BotFather](https://t.me/BotFather) that is an administrator of the channel with only the permission to post messages, and a Content API key from Ghost (Settings, Integrations, Add custom integration).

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

Connect the blog and the channel. Each command asks for the credential without showing it, and tests it before saving it.

```bash
docker exec -it crossbits crossbits connection add ghost blog --url https://example.com
```

```bash
docker exec -it crossbits crossbits connection add telegram channel --chat @channel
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
| `cancel <id>` | Stops a post during its margin |
| `deliver <recipe> --latest` | Publishes a post that already existed. `--post <slug>` picks another, `--now` skips the margin |
| `recipe set <name> --mode live` | Goes from dry run to live. Also `--delay` and `--template` |
| `recipe pause <name>`, `recipe resume <name>` | Stops and starts a recipe |
| `retry <id>`, `mark-sent <id>` | Settle a delivery that failed or is doubtful |
| `alerts <target>` | Sends the notices to a Telegram chat too. Use a private one |
| `backup > file.db` | Writes a copy of the database while the service runs |

### Templates

The text uses `{title}`, `{url}`, `{excerpt}`, `{tags}` and `{author}`, and Telegram's [HTML](https://core.telegram.org/bots/api#html-style). `\n` is a new line. This is the default one:

```
<b>{title}</b>\n\n{url}
```

If a text is too long, the excerpt is cut first and then the title. The link is never cut.

`--tag`, `--exclude-tag` and `--author` pick posts by slug. An internal Ghost tag such as `#no-social` has the slug `hash-no-social`.

### A doubtful delivery

It means that CrossBits sent the request and never learned the result: the connection dropped, Telegram answered with a server error, or the process was killed at that moment. Look at the channel, then run `mark-sent <id>` if the post is there or `retry <id> --not-published` if it is not. `docker stop` and `docker restart` do not cause it, because the service finishes the request first.

## Security

- The image holds the program and the HTTPS certificates: no shell, no package manager. It runs without privileges on a read-only file system, and publishes no port.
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

The tests use fake Ghost and Telegram servers, and kill a real process at each step of the queue. The only direct dependency is [`modernc.org/sqlite`](https://pkg.go.dev/modernc.org/sqlite). A new network is one file in `internal/target` that implements `Target`.
