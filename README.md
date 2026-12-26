<p align="center"><img src="docs/banner.png" alt="CrossBits" width="720"></p>

CrossBits watches a Ghost blog, an RSS or Atom feed, or whatever another program sends it, and posts what is new to Telegram, Bluesky, Mastodon, Threads, Facebook, Discord, Slack, Teams or a webhook. LinkedIn comes later. One Go binary, one SQLite file, one small Docker image that you host yourself.

> **Status:** three sources and nine targets, with a panel. Ghost, Telegram and Discord have been used with real accounts, and RSS has read real feeds. Bluesky, Mastodon, Threads, Facebook, Slack, Teams and the webhooks have only been tested against fake servers. LinkedIn is next in [the plan](PLAN.md) (in Spanish). There is no published image yet.

## What it does

- **Reads the source by itself**: Ghost every 2 minutes, through its Content API, and a feed every 10. They do not need to reach CrossBits. Any other program can send what is new with a webhook.
- **Waits a margin, 10 minutes by default.** Before publishing it reads the post again: a corrected title goes out corrected, and a post you unpublish does not go out.
- **Publishes once.** The database allows one delivery per post and target. If the connection drops in the middle of a request, the delivery is *doubtful*: CrossBits tells you and does not repeat it.
- **Stops by itself.** More than 3 posts in an hour pause the recipe, and nothing older than 48 hours is published. What the source had before the recipe does not count as new.
- **Dry run.** A recipe can write in the log what it would publish, without publishing it.
- **A panel in English and Spanish**, reached only through an SSH tunnel, without a password: three guided steps to the first recipe, connections, recipes with a live preview, what waits, the history and a general pause. It works with the keyboard, a screen reader, a phone and without JavaScript.
- **Encrypted credentials**, with AES-256-GCM and a key that is not in the database nor in its backups.

## Start

You need Docker, a source and a target.

| Source | What it needs |
|---|---|
| Ghost | A Content API key (Settings, Integrations, Add custom integration) |
| RSS | The address of an RSS or Atom feed: a blog, a podcast, a YouTube channel, the releases of a GitHub project |
| [Webhook](#incoming-webhooks) | Nothing. CrossBits makes a secret for the other program |

| Target | Credential | Longest text |
|---|---|---|
| Telegram | A bot made with [@BotFather](https://t.me/BotFather), administrator of the channel with only the permission to post messages | 4096 |
| Bluesky | An app password (Settings, Privacy and security, App passwords), without access to direct messages. Only accounts hosted by Bluesky | 300 |
| Mastodon | An access token of an application of yours (Preferences, Development) with only `profile` and `write:statuses` | 500 |
| [Threads](#threads) | A token of a Meta app of yours. The profile has to be public | 500 |
| Discord | The URL of a webhook of the channel (Integrations, Webhooks) | 2000 |
| [Facebook](#facebook) | A token of a Meta app of yours, for one page | 5000 |
| Slack | The URL of an incoming webhook of a [Slack app](https://api.slack.com/apps) of yours | 4000 |
| [Teams](#teams) | The URL of a webhook of Workflows | 5000 |
| [Webhook](#outgoing-webhooks) | Nothing. CrossBits makes a secret to sign with | 10000 |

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

Connect a source and a target. Each command asks for the credential without showing it, and tests it before saving it.

```bash
docker exec -it crossbits crossbits connection add ghost blog --url https://example.com
```

```bash
docker exec -it crossbits crossbits connection add telegram channel --chat @channel
# docker exec -it crossbits crossbits connection add bluesky sky --handle @name.bsky.social
# docker exec -it crossbits crossbits connection add mastodon masto --url https://mastodon.social
# docker exec -it crossbits crossbits connection add threads threads --handle @name
# docker exec -it crossbits crossbits connection add discord community --channel '#news'
# docker exec -it crossbits crossbits connection add facebook page --page https://www.facebook.com/name
# docker exec -it crossbits crossbits connection add slack work --channel '#news'
# docker exec -it crossbits crossbits connection add teams office --channel General
# docker exec crossbits crossbits connection add rss podcast --url https://example.com/feed.xml
# docker exec crossbits crossbits connection add webhook-in shop --url https://shop.example.com
# docker exec crossbits crossbits connection add webhook-out n8n --url https://n8n.example.com/webhook/news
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

The text uses `{title}`, `{url}`, `{excerpt}`, `{tags}` and `{author}`. Telegram takes its [HTML](https://core.telegram.org/bots/api#html-style), Discord and Teams `**bold**` and `*italic*`, Slack `*bold*` and `_italic_`, and the others only text. `\n` is a new line. This is the default one for Telegram:

```
<b>{title}</b>\n\n{url}
```

If a text is too long, the excerpt is cut first and then the title. The link is never cut.

`--tag`, `--exclude-tag` and `--author` pick posts by slug. An internal Ghost tag such as `#no-social` has the slug `hash-no-social`.

### A doubtful delivery

It means that CrossBits sent the request and never learned the result: the connection dropped, the network answered with a server error, or the process was killed at that moment. Look at the channel, then run `mark-sent <id>` if the post is there or `retry <id> --not-published` if it is not. On Bluesky, `retry` looks for the post first, so it never goes out twice. Mastodon does the same during the first hour. On Threads, CrossBits asks whether the post went out before calling it doubtful, but `retry` publishes it again. `docker stop` and `docker restart` do not cause it, because the service finishes the request first.

## Threads

You need an app of your own, which can stay unpublished and without Meta's review:

1. Make a [Meta app](https://developers.facebook.com/apps/) with the use case *Access the Threads API* and add the permission `threads_content_publish`.
2. In *App roles*, add your account as a *Threads Tester*. Accept the invitation in Threads, in *Account settings, Website permissions*.
3. In the settings of the use case, generate a token for your account and save it in CrossBits.

Some of those tokens last 60 days and others an hour. CrossBits asks Meta before it saves one. If it lasts an hour, write the secret of the Threads app too (in the command, after the token and a space): CrossBits uses it once to get a token of 60 days and does not save it.

CrossBits renews the token every week. If it cannot, it sends a notice, and there are weeks left to save another one.

## Facebook

It posts on a page, not on a profile:

1. Make a [Meta app](https://developers.facebook.com/apps/) with the use case for managing a page, and publish it. While it is in development, only you see what it posts.
2. In the [Graph API Explorer](https://developers.facebook.com/tools/explorer/), choose your app and make a token with `pages_manage_posts`, `pages_read_engagement` and `pages_show_list`. Choose your page when it asks.
3. Save it in CrossBits with the secret of the app (in the command, after the token and a space). Those tokens last some hours, and CrossBits uses the secret once to get one that lasts.

CrossBits only keeps the token of that page, which has no expiry date. Meta can still cancel it, for example when you change your password.

## Teams

In Teams, open *Workflows* and choose the template *Send webhook alerts to a channel*, or the one to a chat. The ones for specific people do not work, because they ask for a Microsoft login.

Teams answers when the workflow takes the message, before it is in the channel. So a delivery can be *sent* and not be there: look at the first one, and at the runs of the workflow if it is missing. The workflow belongs to a person: add another owner so it does not stop if that person leaves.

## Webhooks

### Incoming webhooks

They are off by default and have their own port, so the panel is never published with them. To turn them on, write this in `.env` and run `docker compose up -d`:

```
CROSSBITS_HOOKS=:8791
CROSSBITS_HOOKS_URL=https://hooks.example.com
```

The port listens on `127.0.0.1`. To receive from the internet, put your HTTPS proxy in front of 8791, never of 8790. Then add a **Webhook** source: it gives you an address and a secret, shown once.

```bash
curl https://hooks.example.com/in/shop \
  -H "Authorization: Bearer $SECRET" \
  -H "Content-Type: application/json" \
  -d '{"title": "A new offer", "url": "https://shop.example.com/offer"}'
```

`title` and `url` are required, and the link has to belong to the site of the connection. `id`, `excerpt`, `image`, `tags` and `author` are optional. Sending the same `id` again corrects the item while it waits and never publishes it twice. Without an `id`, the link is the id.

The sender proves that it has the secret in one of these ways:

- The headers of [Standard Webhooks](https://www.standardwebhooks.com), no older than 5 minutes. The best one if it can sign.
- `X-Hub-Signature-256`, as GitHub signs.
- `Authorization: Bearer <secret>`, for programs that cannot sign.

### Outgoing webhooks

Each item goes as a `POST` with JSON, signed as Standard Webhooks says:

```json
{"type": "item.published", "timestamp": "…", "data": {"id": "…", "text": "…", "title": "…", "url": "…", "excerpt": "…", "image": "…", "tags": [], "authors": [], "published_at": "…"}}
```

`webhook-id` stays the same if a delivery is tried again. The address has to be public and use HTTPS. Any 2xx answer counts as delivered.

### Feeds

An entry needs a title, a link and a date, and the link has to go to the site of the feed. A feed that sends its links through a counter on another site is refused. A feed only shows its latest entries: one that disappears during the margin is cancelled, unless it left because newer ones pushed it out.

## Security

- The image holds the program and the HTTPS certificates: no shell, no package manager. It runs without privileges on a read-only file system, and its ports, the panel's and the one of incoming webhooks, are only on `127.0.0.1`.
- The panel has no password to steal. Its links and sessions are random, and only their hashes are saved. It refuses requests from other sites, from other local ports and with another host name.
- Every request goes through one client that only allows HTTPS, refuses private addresses, follows no redirect and limits the size of the answer.
- An item is only published if its link belongs to its source.
- An incoming webhook without the right secret always gets the same answer, whether its address exists or not.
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

The tests use fake sources and networks, and kill a real process at each step of the queue. The only direct dependency is [`modernc.org/sqlite`](https://pkg.go.dev/modernc.org/sqlite). A new target is one file in `internal/target` that implements `Target`, and a new source one in `internal/source` that implements `Source`. Each also needs its entry and its case in `internal/service/kinds.go`, its form and its logo. To look at the panel with invented data, see `cmd/crossbits/demo_test.go`. Every text has its Spanish version in `internal/text/es.go`, and a test fails if one is missing.

## License

[MIT](LICENSE). The fonts of the panel have [their own](internal/panel/assets/fonts/README.md). The logos of the services belong to their owners.
