# Shirase

Shirase (知らせ, Japanese for "news") sends the notifications of your apps. Plug in the channels you need, one brick at a time, and use them all through one API. Your apps send and forget: Shirase queues, tries again and keeps track.

| Brick | What it needs | Follows |
|---|---|---|
| Email | An AWS account (Amazon SES) | Sent, delivered, bounced, marked as spam |
| SMS | The same AWS connection (Amazon SNS) | Sent |
| Slack | The webhook address of a channel | Sent |
| Discord | The webhook address of a channel | Sent |
| WhatsApp | A WhatsApp Business account, and a template approved by Meta | Sent |
| Browser push | Nothing | Sent |

One container and a PostgreSQL. No public URL needed.

## Try it

```sh
curl -O https://raw.githubusercontent.com/ermos/shirase/main/compose.yaml
DEMO=1 docker compose up
```

Then open http://localhost:8080. The demo simulates AWS: no account needed, and no email or SMS leaves your machine. The other bricks are real.

## Deploy it

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/ermos/shirase)

Or on any machine with Docker, with the same file:

```sh
docker compose up -d
```

Or anywhere with your own PostgreSQL:

```sh
docker run -d -p 8080:8080 -e DATABASE_URL=postgres://user:password@host:5432/shirase ghcr.io/ermos/shirase
```

Then open it:

1. **Choose a username and a password.** The first visitor does, so do it right away, or start Shirase with `ADMIN_PASSWORD`. Add the rest of your team on the Server page.
2. **Create a project**, one per app or product. Each has its own senders, channels, API keys and messages.
3. **Plug in a brick.** Slack and Discord take a webhook address. For email and SMS, paste one command in AWS CloudShell, then paste back what it prints: Shirase creates the rest. It is done once: all projects share the same AWS account.
4. **Send a test** from the page of the brick.

New AWS accounts are in a sandbox for both SES and SMS, and only reach verified addresses and numbers. Shirase tells you, and links to the page that lifts it.

Put Shirase behind HTTPS (Caddy, Traefik, your platform) before you use it over the internet.

## Send a message

```sh
curl https://shirase.example.com/api/v1/messages \
  -H "Authorization: Bearer $SHIRASE_API_KEY" \
  -H "Idempotency-Key: deploy-1234" \
  -d '{ "channel": "slack", "to": "ops", "text": "Version 2.1 is live" }'
```

The API key says which project is sending. The answer is `{"id": "..."}`: from there the message is saved, and your app is done.

Only `channel` and `to` are common to all, the rest depends on the channel. A field that a channel does not have is refused rather than ignored.

| Channel | `to` | Other fields |
|---|---|---|
| `email` | One address or a list | `subject`, `html` and/or `text`, optional `from` (the project has a default), `cc`, `bcc`, `reply_to` |
| `sms` | A phone number, `+33612345678` | `text`, optional `from` (sender name, where the country allows it) |
| `slack` | The name you gave the channel | `text` |
| `discord` | The name you gave the channel | `text` |
| `whatsapp` | A phone number, `+33612345678` | `text`, put on a single line in your template |
| `push` | Your own id for the user | `subject`, `text`, optional `url` to open |

Every channel also takes `expires_in`, in seconds: how long to keep trying, 24 hours by default. Lower it for what is useless late, such as a login code.

### From Go

```sh
go get github.com/ermos/shirase/client
```

```go
import shirase "github.com/ermos/shirase/client"

notifier, err := shirase.New("https://shirase.example.com", os.Getenv("SHIRASE_API_KEY"))

id, err := notifier.Send(ctx, shirase.Message{
	Channel:        shirase.Email,
	To:             []string{"kim@example.com"},
	Subject:        "Welcome",
	Text:           "Glad to have you.",
	IdempotencyKey: "welcome-42",
})
```

`Send` tries up to 5 times while Shirase does not answer, without ever making two messages. Give it a context with a deadline to wait less. `Get` and `Find` follow a message, `Alert` raises an [alert](#alerts). No dependencies.

## Follow a message

You rarely need to. For those that matter, ask by id, or by the reference you sent as `Idempotency-Key`:

```sh
curl "https://shirase.example.com/api/v1/messages?idempotency_key=deploy-1234" -H "Authorization: Bearer $SHIRASE_API_KEY"
curl https://shirase.example.com/api/v1/messages/{id} -H "Authorization: Bearer $SHIRASE_API_KEY"
```

| Status | Meaning |
|---|---|
| `queued`, `sending` | On its way. `error` says why the last try failed, if there was one |
| `sent` | Accepted by the provider. The last word for every channel but email |
| `delivered` | Email: accepted by the server of the recipient |
| `bounced`, `complained` | Email: refused by that server, or marked as spam |
| `failed` | Given up. It can be sent again from the dashboard |

## What Shirase guarantees

- **An accepted message is not lost.** It is in PostgreSQL before the API answers. If an instance dies while sending, another one, or the next start, takes the message back within 2 minutes.
- **An outage is waited out.** Shirase tries again after 30 seconds, then less and less often, up to every hour, until the message expires. A refusal, such as a wrong address, fails at once.
- **The same `Idempotency-Key` never makes two messages.** So if the API does not answer, send the request again with the same key.
- **A message can go out twice**, only if Shirase dies between the moment the provider accepts it and the moment that is saved.

You can run several instances on the same database.

## Alerts

On the Alerts page of a project, choose who hears about problems and from which level: a Slack or Discord channel, a WhatsApp or phone number, an email address, a browser. Pick another channel than the one you worry about: an email will not tell you that emails are down.

| Level | What Shirase reports by itself |
|---|---|
| `error` | A message or a webhook call failed for good |
| `warn` | An email bounced or was marked as spam, or a message is still not sent after about 2 minutes of tries |
| `info` | A message that was delayed is finally sent |

Your apps can send their own, without knowing who listens:

```sh
curl https://shirase.example.com/api/v1/alerts \
  -H "Authorization: Bearer $SHIRASE_API_KEY" \
  -d '{ "level": "warn", "title": "Stock is low", "text": "2 blue shirts left" }'
```

`text` is optional. The answer says how many channels listen to this level: `{"channels": 2}`.

An alert goes out within seconds. The same one again, with the same title and text, is counted and told every 15 minutes at most.

## Browser push

The page of the brick gives you two files for your site and the code to subscribe a user. Your backend then forwards the subscription to `POST /api/v1/push/subscriptions`, with your id for the user. A user can have several browsers, and gets the notification on each.

## Webhooks

Shirase posts `message.sent`, `message.delivered`, `message.delayed`, `message.bounced`, `message.complained` and `message.failed` to the addresses you add to a project. Calls are signed following [Standard Webhooks](https://www.standardwebhooks.com), and tried again for 24 hours.

## Settings

| Variable | Default | |
|---|---|---|
| `DATABASE_URL` | | The PostgreSQL to use. Required. |
| `ADMIN_USERNAME` | `admin` | The user `ADMIN_PASSWORD` is for. |
| `ADMIN_PASSWORD` | | Creates this user, or replaces their password. Also the way back in if you forget it. |
| `RETENTION_DAYS` | `90` | Messages older than this are deleted. `0` keeps them forever. |
| `PORT` | `8080` | |
| `DEMO` | | `1` simulates AWS. |

## Good to know

- Everything is in PostgreSQL, including the AWS secret key, the WhatsApp tokens and the webhook addresses, which are not encrypted. Treat the database and its backups as secrets, and do back it up. On AWS, use an IAM role instead and leave the keys empty.
- Projects separate your apps, not your colleagues: every user sees and changes all of them.
- A domain belongs to one project, which is the only one to send from it. A subdomain can go to another project.
- Attachments, templates and scheduled sends are not supported.

## Develop

Go server at the root, React app in `web/`. The server embeds the built app.

```sh
make demo              # API on :8080, AWS simulated, PostgreSQL in Docker
cd web && pnpm dev     # interface with hot reload
make test lint
make build             # single binary
```

To add a brick, implement `brick` in `internal/app/bricks.go`, register it in `New` and give it a page in `web/src/Bricks.tsx`.

## License

[AGPL v3](LICENSE). If you change Shirase and let others use it over a network, offer them your source code.

The two files you copy into your own site, `shirase-push.js` and `shirase-sw.js`, are under the [MIT license](https://opensource.org/license/mit) instead, so your site can stay closed source. So is the Go client, in [`client/`](client/LICENSE).
