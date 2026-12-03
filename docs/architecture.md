# Architecture

## One engine, two shells

```
            ┌──────────────── Svelte 5 interface (src/) ────────────────┐
            │  api.ts: call(method, params), upload, downloads, events  │
            └───────────────┬───────────────────────────┬───────────────┘
                 POST /api/rpc/<method>          invoke("rpc", …)
                 SSE /api/events                 event "mail-event"
            ┌───────────────┴──────────┐   ┌────────────┴───────────────┐
            │ lowmail-server (axum)    │   │ src-tauri (Tauri 2)        │
            │ sessions, CSRF, uploads, │   │ accounts, keyring, native  │
            │ downloads, embedded UI   │   │ dialogs, notifications     │
            └───────────────┬──────────┘   └────────────┬───────────────┘
                            └──────────┬────────────────┘
                     lowmail_core::rpc::dispatch(client, method, params)
                                       │
                         lowmail_core::service::MailClient
                ┌───────────┬──────────┼───────────┬──────────────┐
             imap/        mime.rs   compose.rs   smtp.rs      sieve.rs     store.rs
          pool, SORT,    reading,   replies,     lettre      ManageSieve   SQLite
          IDLE watch     sanitize   MIME build               rules ⇄ Sieve
```

`MailClient` is one signed-in account: the web server keeps one per browser session (the password lives only inside it), the desktop one per account (the password comes from the OS credential store).

## IMAP

- `imap::Pool` keeps up to `IMAP_CONNECTIONS` signed-in connections. Every operation runs through the `with_conn!` macro: a time limit, and one retry on a fresh connection after a network error for read-only operations.
- A connection remembers the selected folder; reselecting the same folder is a `NOOP`, so new and removed messages are seen.
- The list is `UID SORT` (or `UID SEARCH` without SORT), returning every UID in order; the UI loads summaries for the rows it shows (`messages.summaries`), so a folder of 100 000 messages scrolls without loading them all.
- Summaries come from `BODY.PEEK[HEADER.FIELDS (...)]` parsed with mail-parser (encoded words and charsets) plus `BODYSTRUCTURE` for the attachment icon.
- Messages are fetched whole with `BODY.PEEK[]` and cached in memory (64 MB per account); attachments are cut from the cached message.
- `imap::watch` runs IDLE on a connection of its own (polling every minute when the server has no IDLE), reports new mail with the newest unread summaries, and refreshes other folders' counters every four minutes.
- Folder names are modified UTF-7 on the wire and decoded for display; roles come from SPECIAL-USE or well-known names; a personal `INBOX.` namespace is shown as top level.

## Reading safely

`mime::parse_message` builds the HTML view (HTML parts as they are, text parts converted with links and quote levels, inline images as `data:` URLs) and `sanitize::sanitize` cleans it with ammonia: no scripts, event handlers, forms, `javascript:` or `data:` links; remote images, CSS `url()` and `@import` removed unless the reader allows remote content. The UI then renders it in an `<iframe sandbox="allow-same-origin allow-popups">` (no scripts) whose document carries its own Content-Security-Policy; link clicks are intercepted and opened outside the app.

## Composing

`compose::prepare` builds replies and forwards (recipients, `Re:`/`Fwd:` without stacking `RES:`/`ENC:`, `In-Reply-To`/`References`, localized quote header), `compose::build` the MIME message with mail-builder: `multipart/alternative` text + HTML, `multipart/related` for pasted images (moved from `data:` URLs to `cid:` parts), `multipart/mixed` for files. The SMTP copy has no `Bcc` header; the copies in Sent and Drafts keep it. Drafts carry an `X-LowMail-Draft` header (identity, original message, format) so they reopen as they were.

## Outbox (undo send)

`outbox::Outbox` holds messages before they go out; each `MailClient` has one. `messages.sendLater { draft, saveCopy, delaySeconds | sendAt }` checks the message (recipients, sender, attached files) and holds it, returning an `OutboxItem` with an id; `messages.cancelSend { id }` hands the `Draft` back exactly as it came in (the identity's automatic Bcc and Reply-To are added only when sending), so the editor reopens with everything; `messages.outbox` lists what is held. Every held message has a tokio timer; when it fires, the message goes through `MailClient::send` like an immediate send (SMTP, copy in Sent, draft deleted, original flagged answered or forwarded) and the result is a `MailEvent`: `outboxSent`, or `outboxFailed`, after which the message stays in the outbox, marked failed, and a copy is saved in Drafts when the server allows. A failed message stays until it is reopened (`messages.cancelSend`), dismissed (`messages.outboxDismiss { id }`, which the page calls when the user closes the failure toast of a message saved in Drafts) or 24 hours pass; failed messages do not count toward the limit of 50 waiting ones. Events travel the usual way (SSE on the web, the `mail-event` Tauri event on the desktop, where the page also listens to the outbox events of accounts not on screen).

The outbox lives in the engine, so it outlives the page: on the web a held message survives closing the tab because the session holds it; `MailClient::close` (sign-out, expired or evicted session, server shutdown) sends everything still waiting at once. `Outbox::flush` sends all waiting messages together, each in its own task, and waits at most `FLUSH_TIMEOUT` (2 minutes) for all of them; expired sessions close together too. The web server stops on Ctrl+C or SIGTERM (`docker stop`, systemd): `AppState::shutdown` runs inside the graceful-shutdown signal, so it closes every session (sending what they hold) before the server waits for connections, then ends the SSE streams, which would otherwise keep that wait going for as long as a tab is open. Give the container enough time to stop (`stop_grace_period` in compose.yaml). The desktop sends held messages before it exits: every `RunEvent::ExitRequested` is held back until the one flush (a `OnceCell` shared with the `RunEvent::Exit` fallback) is done, so a second Quit cannot cut it short; a restart, which cannot be held back, sends them before returning. Accounts sign in without holding the clients lock, so quitting never waits for a connection that hangs. Before installing an update the page downloads it first, then calls `outbox_close` (send now and hold nothing more, also for accounts signed in afterwards) and `outbox_open` if the install fails.

Extension points for scheduled sending ("send at a date and time"):

- `sendAt` is already an absolute time; `outbox::MAX_HOLD` (5 minutes) is the only limit, there because the outbox is in memory.
- Persistence: write each `Entry` (draft, `save_copy`, `send_at`) to `store.rs` in `hold`, delete it in `cancel` and after delivery, and reload the entries when an account signs in, scheduling them with the same `hold` path. Uploaded files are in memory for 24 hours, so a persisted entry must keep its attachment bytes (resolve them at hold time) instead of upload ids.
- Who sends while nobody is signed in: the desktop keeps its clients; the web server needs the password, which it only has during a session, so scheduled web sends would be flushed or kept for the next sign-in, a policy to choose in that wave.
- `MailClient::close` calls `Outbox::close`, which sends waiting messages now; scheduled entries would instead stay persisted and be skipped by the flush (a per-entry kind: undo hold or scheduled).

## Filters

The rules are kept as JSON inside the Sieve script LowMail writes (`# lowmail:<base64>`), so they can be edited again; the script itself is plain Sieve (`fileinto`, `imap4flags`, `copy`, `vacation` with `date`/`relational`, `body`, `reject`). Scripts written by other tools are shown, not overwritten.

## Tests

`lowmail-testserver` is a real IMAP4rev1/SMTP/ManageSieve server in memory (SORT, IDLE, UIDPLUS, MOVE, SPECIAL-USE, QUOTA, LITERAL+), seeded with varied messages. The engine's end-to-end tests (`crates/lowmail-core/tests/e2e.rs`) and the web server's HTTP tests (`crates/lowmail-server/tests/http.rs`) run against it, and `lowmail demo` uses it for local development.
