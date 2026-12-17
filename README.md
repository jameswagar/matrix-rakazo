# matrix-rakazo

A [mautrix-go](https://github.com/mautrix/go) `bridgev2` bridge that exposes
Rakazo agents as Matrix chats, including on Beeper. Each selected agent becomes a
DM with a ghost user that carries the agent's name and mascot.

It replaces the Matrix side of
[rakazo-drawbridge](https://github.com/FuturePresentLabs/rakazo-drawbridge). The
main reason is **end-to-bridge encryption**: mautrix-go provides encryption,
double puppeting, backfill and Matrix media, so this repository only has to speak
Rakazo.

## What is bridged

- **Agent → Matrix:** completed agent replies, as sanitized Markdown HTML with the
  original Markdown kept as the plain-text body. Long replies are split within the
  event size budget, and a code fence that spans a split is reopened. Attachments
  are bridged, and external Markdown images become links.
- **Matrix → agent:** text, notices, emotes, images, video, audio, files and
  stickers, sent to the agent's existing Rakazo thread. Each send carries a client
  nonce derived from the Matrix event, so retrying the same event cannot post twice.
- **Replies and threads:** quoted replies keep their target. An agent's reply to a
  message sent in a Matrix thread lands in that thread.
- **Reactions:** Rakazo tapbacks (one-emoji owner replies) appear as Matrix
  reactions. Reactions, edits and deletes from Matrix are refused with a visible
  error, because Rakazo cannot remove or rewrite a sent message.
- **History:** backfill comes from Rakazo's paginated thread.
- Only completed messages are bridged. A new chat waits until the agent is not in
  the middle of a run.

Not bridged: tool output and reasoning, Rakazo thread clears, and orchestration
features from rakazo-drawbridge such as acknowledgement promises, IRC, `orch` and
fleet tooling. Those remain a separate concern.

## Delivery guarantees

The poller keeps a per-chat cursor. It is written only from the portal event loop
after an event has been handled, and it never moves past a message whose handling
failed. A failed message is retried before any later message counts as delivered.
Rows that were already bridged are deduplicated by Rakazo message ID.

## Build

```sh
./build.sh            # produces ./matrix-rakazo; uses -tags goolm (no libolm)
go test -race ./...
```

SQLite needs CGO, so build on the target OS or with a matching C toolchain.

## Run on Beeper

```sh
bbctl run --type bridgev2 --custom-startup-command /usr/local/bin/matrix-rakazo sh-rakazo
```

The Beeper `bridgev2` template enables `encryption.allow`, `default` and `require`.
Log in through the bridge bot (`login token`) or the provisioning API, and supply
the Rakazo server URL and a bearer token. The Space is optional; if you leave it
empty, the token's default Space is used.

## Configuration (`network:`)

```yaml
poll_interval: 5s
resync_interval: 5m
agents:
    all: true        # every active agent
    ids: []          # with all: false, the union of these…
    names: []        # …exact names (case-insensitive)…
    fleet: false     # …and the fleet orchestrator plus its direct children
```

## License

Apache-2.0. See [NOTICE](NOTICE) for attribution.
