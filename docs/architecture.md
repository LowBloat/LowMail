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
- Search operators (`from:ana -is:read has:attachment in:all`) are parsed in the interface by `src/lib/search-query.ts` into a `Query` tree (AND, OR, NOT, terms) sent inside the list filter; `imap/search.rs` turns it into one IMAP search key (binary prefix `OR`, groups in parentheses, quoted strings or LITERAL+ literals, `CHARSET UTF-8` for non-ASCII). `in:` only picks the folder, in the interface. `has:attachment` has no IMAP key: `HEADER Content-Type` narrows to messages whose top-level type is not `text/*` (the only ones that can carry files) and their `BODYSTRUCTURE` decides with the same test as the list's paperclip. The query is searched twice, with the narrowing in place of `has:attachment` and with "no message", so only the messages the two disagree on are checked, which is exact inside OR and NOT too. Messages are checked in result order (the every-folder search stops once it has enough), verdicts are cached per folder, UIDVALIDITY and UID (rows already listed count), and one search checks at most 10 000 new messages: past that, in a large folder seen for the first time, the content type alone decides for the rest, and later searches check further.
- Saved searches are kept per account in the store (`kv` key `savedSearches`, RPC `searches.list/save/delete`), so the web server and the desktop app share the code.
- `imap::watch` runs IDLE on a connection of its own (polling every minute when the server has no IDLE), reports new mail with the newest unread summaries, and refreshes other folders' counters every four minutes.
- Folder names are modified UTF-7 on the wire and decoded for display; roles come from SPECIAL-USE or well-known names; a personal `INBOX.` namespace is shown as top level.

## Reading safely

`mime::parse_message` builds the HTML view (HTML parts as they are, text parts converted with links and quote levels, inline images as `data:` URLs) and `sanitize::sanitize` cleans it with ammonia: no scripts, event handlers, forms, `javascript:` or `data:` links; remote images, CSS `url()` and `@import` removed unless the reader allows remote content. The UI then renders it in an `<iframe sandbox="allow-same-origin allow-popups">` (no scripts) whose document carries its own Content-Security-Policy; link clicks are intercepted and opened outside the app.

## Trust signals

`trust.rs` judges each message for the reading pane (`Message.trust`), so both shells show the same signals:

- **Authentication-Results** (RFC 8601): only the topmost header counts, because the receiving server adds its own on top and strips forged copies of its own id only. It is trusted when its authserv-id has the same registrable domain as the account's e-mail domain or IMAP host, when it is the message's only header, or when it has no authserv-id (Microsoft 365). Results come from it and from the headers right below it with exactly the same authserv-id, stopping at the first other id (never from sibling ids or lower copies); otherwise nothing is shown. SPF, DKIM and DMARC become a verdict: fail when DMARC fails or SPF and DKIM both fail; pass when DMARC passes or, with nothing failing and no DMARC policy, when SPF (`smtp.mailfrom`) or DKIM (`header.d`) passes for the From address's registrable domain (relaxed alignment; anyone can pass SPF and DKIM for their own domain); partial otherwise, and also when the sender checks below warn about the From address, so "verified" never sits next to an impersonation warning.
- **Sender**: a display name that contains another organisation's address (skipped only for mailing lists that rewrite From to their own address, `x via List`, with the From domain matching `List-Id`/`List-Post`), a From domain that imitates a known domain (the account's, identities', contacts' and collected recipients' domains): the same skeleton after folding homoglyphs and punycode, or a Damerau-Levenshtein distance of 1 (2 for names of 8+ characters) on the name under the same suffix (large mail providers and names with letters added in front are not reported); and a Reply-To in another organisation.
- **Links and trackers**: after ammonia, a pass over the sanitized HTML marks links whose text shows a URL or domain (the first one counts) of another organisation with `data-lm-link-host` (the text as the reader sees it: invisible characters and elements hidden by inline style are left out; bare names like `Node.js` or `ASP.NET` are not domains; mail cannot set `data-*` itself; the frame asks before opening them and its link tooltip always shows the real address; replies and forwards drop the mark) and counts blocked remote images and tracking pixels (1x1, hidden, or from a short list of tracker hosts), which stay blocked even when remote images are allowed.

## Composing

The editor (`src/lib/editor/`, loaded on demand) is Tiptap mounted in a sandboxed frame with its own Content-Security-Policy, so quoted mail and pasted content neither run nor restyle the app. Its schema writes formatting as inline styles (quotes made with the toolbar get the same inline style as quoted mail). Top-level parts of the body the schema cannot hold without loss (the quoted original, a forwarded message, a signature with tables) are wrapped in `data-lm-raw` blocks on load, shown and edited in place as they are, and unwrapped on output (`html.ts`: `prepareForEditor` / `finishForMail`). Pasted HTML is cleaned (scripts, styles, frames, forms, event handlers, unsafe links) before the schema keeps what it knows; pasted and dropped images become `data:` images.

`compose::prepare` builds replies and forwards (recipients, `Re:`/`Fwd:` without stacking `RES:`/`ENC:`, `In-Reply-To`/`References`, localized quote header), `compose::build` the MIME message with mail-builder: `multipart/alternative` text + HTML, `multipart/related` for pasted images (moved from `data:` URLs to `cid:` parts), `multipart/mixed` for files. The SMTP copy has no `Bcc` header; the copies in Sent and Drafts keep it. Drafts carry an `X-LowMail-Draft` header (identity, original message, format) so they reopen as they were.

## Unsubscribing

`unsubscribe.rs` reads `List-Unsubscribe` (RFC 2369) and `List-Unsubscribe-Post` and picks the method in the engine: with `List-Unsubscribe=One-Click` and an `https:` URI it sends the RFC 8058 POST itself (reqwest, HTTP/1.1 on rustls, no cookies, credentials, referrer or proxy, at most 3 redirects, 15 s in all, name lookups included); else it sends the `mailto:` e-mail through the account's SMTP (a copy in Sent when the "Keep a copy in Sent" setting is on; the interface shows its whole subject and body, which the message chose, before sending); else it hands the page back for the browser. The message's other ways come along as `alternatives`, and `messages.unsubscribe` takes a `method`, so when one-click is refused or fails the interface offers the e-mail or the page instead. The POST only reaches public addresses: `https` only, no credentials in the URL, and private, loopback, link-local, CGNAT, multicast and reserved addresses refused for IP literals, for every redirect and in the resolver the client connects with, so DNS answers cannot point it inside the network. Lists left are kept in the `unsubscribed` table by `List-Id`, else the sender's address (not the domain, which may be shared by many lists), and later messages of the list say so.

## Outbox (undo send)

`outbox::Outbox` holds messages before they go out; each `MailClient` has one. `messages.sendLater { draft, saveCopy, delaySeconds | sendAt }` checks the message (recipients, sender, attached files) and holds it, returning an `OutboxItem` with an id; `messages.cancelSend { id }` hands the `Draft` back exactly as it came in (the identity's automatic Bcc and Reply-To are added only when sending), so the editor reopens with everything; `messages.outbox` lists what is held. Every held message has a tokio timer; when it fires, the message goes through `MailClient::send` like an immediate send (SMTP, copy in Sent, draft deleted, original flagged answered or forwarded) and the result is a `MailEvent`: `outboxSent`, or `outboxFailed`, after which the message stays in the outbox, marked failed, and a copy is saved in Drafts when the server allows. A failed message stays until it is reopened (`messages.cancelSend`), dismissed (`messages.outboxDismiss { id }`, which the page calls when the user closes the failure toast of a message saved in Drafts) or 24 hours pass; failed messages do not count toward the limit of 50 waiting ones. Events travel the usual way (SSE on the web, the `mail-event` Tauri event on the desktop, where the page also listens to the outbox events of accounts not on screen).

The outbox lives in the engine, so it outlives the page: on the web a held message survives closing the tab because the session holds it; `MailClient::close` (sign-out, expired or evicted session, server shutdown) sends everything still waiting at once. `Outbox::flush` sends all waiting messages together, each in its own task, and waits at most `FLUSH_TIMEOUT` (2 minutes) for all of them; expired sessions close together too. The web server stops on Ctrl+C or SIGTERM (`docker stop`, systemd): `AppState::shutdown` runs inside the graceful-shutdown signal, so it closes every session (sending what they hold) before the server waits for connections, then ends the SSE streams, which would otherwise keep that wait going for as long as a tab is open. Give the container enough time to stop (`stop_grace_period` in compose.yaml). The desktop sends held messages before it exits: every `RunEvent::ExitRequested` is held back until the one flush (a `OnceCell` shared with the `RunEvent::Exit` fallback) is done, so a second Quit cannot cut it short; a restart, which cannot be held back, sends them before returning. Accounts sign in without holding the clients lock, so quitting never waits for a connection that hangs. Before installing an update the page downloads it first, then calls `outbox_close` (send now and hold nothing more, also for accounts signed in afterwards) and `outbox_open` if the install fails.

## Scheduled sending

The outbox is for seconds; "send at a date and time" is `scheduled.rs`. `scheduled.create { draft, saveCopy, sendAt }` checks the message like a send, resolves the attached files to their bytes (uploads only live 24 hours in memory) and writes everything to the `scheduled` and `scheduled_files` tables of the store, then deletes the draft from the server. `scheduled.list`, `scheduled.reschedule { id, sendAt }` and `scheduled.cancel { id }` (which hands the `Draft` back with its files uploaded again, for the editor) manage them; at most `MAX_SCHEDULED` (200) per account, up to 5 years ahead.

Every signed-in `MailClient` runs one timer loop (`scheduled::spawn_loop`) for its timed work, scheduled sends and snooze wakes: it sleeps until the next due time (at most a minute, so clock changes and other sessions' edits are noticed) and is woken early by `check_timers` when something is added. A due message is claimed in the store before it goes through `MailClient::send`, so two sessions of the same owner never send it twice; a connection failure is retried after 5 minutes (4 attempts in all); any other failure keeps the message, marked failed (`scheduledFailed`), for the user to edit. Closing the account does not send scheduled messages early: they stay in the store.

Who sends: the desktop keeps its accounts signed in and, at startup, signs in those with scheduled messages or snoozes (`Store::owners_with_timers`) whose password is in the OS credential store. The web server only has the password while a session exists, so on the web a message goes out at its time only while the user has a session; one whose time passed with nobody signed in goes out at the next sign-in. The interface says so where a time is picked.

## Labels

Labels are IMAP keywords (`$label_<slug>`, `labels.rs`), so they live on the messages on the server and other clients that show keywords see them. The name and colour are kept in the store (`kv` key `labels`); the keyword is made once, when the label is created, so renaming or recolouring never rewrites messages. A new label needs a server that accepts new keywords (`\*` in PERMANENTFLAGS of INBOX); otherwise `labels.list` reports `canCreate: false` and creating fails. `messages.labels { folder, uids, add, remove }` stores the keywords; deleting a label removes its keyword from every folder. Search uses `KEYWORD` (`label:` in the search box).

## Snooze

`messages.snooze { folder, uids, until }` moves the messages to the Snoozed folder (found by name, created on first use) and records, per message, the folder it came from and the wake time in the store (`snoozed` table, keyed by folder and UID; UIDPLUS gives the new UIDs). The timer loop above moves them back at that time, marks them unread and emits `snoozeWoke`; for 3 days, while unread, they show on top of a list sorted by date. `messages.unsnooze` brings them back now; snoozing again from Snoozed only changes the time.

The wake time is kept by this LowMail instance, not by the IMAP server: other mail apps see the message in Snoozed until LowMail wakes it, and on the web that happens while the user has a session (otherwise at the next sign-in), on the desktop while the app runs. A message moved out of Snoozed by hand (or deleted) is forgotten when its time comes.

## Calendar invitations

`calendar.rs` is a small iCalendar reader and writer (no crate: unfolding, quoted parameters, RFC 6868 caret escapes, TEXT escapes, folding at 75 octets, size and depth limits). `mime::parse_message` collects `Message.invites` from `text/calendar`, `application/ics` and `.ics` attachments (at most five, the same event inline and attached counted once): method (REQUEST, CANCEL, REPLY, PUBLISH; none is PUBLISH), UID, SEQUENCE, RECURRENCE-ID, summary, place, organizer, attendees with PARTSTAT and ROLE, RRULE fields for a sentence in the interface, STATUS. Times carry the wall clock, the TZID and, when the instant is known, `utc`: the invitation's own VTIMEZONE is evaluated (STANDARD/DAYLIGHT observances with yearly RRULEs and RDATEs; the first of a repeated hour, the offset before a skipped one), `Z` and UTC names directly. There is no time-zone database in the engine: a TZID without a VTIMEZONE comes with `utc: null`, and the interface (`src/lib/invite-time.ts`) resolves it with `Intl`; floating times are read in the user's zone, all-day events end the day before DTEND.

`invites.rs` fills in what depends on the user (which attendee is the account or an identity, whether the invitation can be answered) and answers: `calendar.respond { folder, uid, part, eventUid, status, comment?, subject?, saveCopy }` rereads the calendar from the message, builds the REPLY (`calendar::build_reply`: METHOD:REPLY, the event's UID, SEQUENCE, RECURRENCE-ID and times, the referenced VTIMEZONEs, DTSTAMP, ORGANIZER and one ATTENDEE, the invited address as the organizer listed it, with PARTSTAT and an optional COMMENT), sends it to the organizer from the invited identity as `multipart/alternative` text + `text/calendar; method=REPLY`, keeps a copy in Sent when asked, and stores the answer per UID and RECURRENCE-ID with its SEQUENCE (`kv` key `inviteResponses`). An answer to a lower SEQUENCE is shown as given to an earlier version.

## Screener

`screener.rs`, off by default (`screener.get/setEnabled/list/decide/undo/forget`). Turning it on records every sender in the inbox (`kv` `screenerKnown`), creates the Screener folder and sets a mark: the inbox's UIDVALIDITY and UIDNEXT. Screening runs where new mail is noticed, so both shells share it: `imap::watch` screens the UIDs it sees arrive (and looks again before going back to IDLE, since mail can arrive while a batch is moved), and when it starts (sign-in, reconnection) screens everything from the mark on; the web server therefore screens while a session exists and catches up at the next sign-in. `screener::decide` keeps mail without a sender, from the account's addresses and identities, contacts and collected addresses, allowed senders, the inbox snapshot, mailing lists (`List-Id`, `List-Post`, `Precedence: list`) and replies to a Message-ID found in Sent; blocked senders go to Junk (also with screening off), the rest to the Screener folder. Messages marked "Not junk" and messages whose INTERNALDATE is more than an hour older than the last pass (moved back into the inbox, which keeps the date) are left alone. Allow and block move the sender's waiting mail (`UID SEARCH FROM`, then an exact address match) and remember the sender; undo forgets them and moves the mail back. Nothing is ever deleted.

## Filters

The rules are kept as JSON inside the Sieve script LowMail writes (`# lowmail:<base64>`), so they can be edited again; the script itself is plain Sieve (`fileinto`, `imap4flags`, `copy`, `vacation` with `date`/`relational`, `body`, `reject`). Scripts written by other tools are shown, not overwritten.

## Tests

`lowmail-testserver` is a real IMAP4rev1/SMTP/ManageSieve server in memory (SORT, IDLE, UIDPLUS, MOVE, SPECIAL-USE, QUOTA, LITERAL+), seeded with varied messages. The engine's end-to-end tests (`crates/lowmail-core/tests/e2e.rs`) and the web server's HTTP tests (`crates/lowmail-server/tests/http.rs`) run against it, and `lowmail demo` uses it for local development. The Playwright suite (`e2e/`, `bun run e2e`) drives the real webmail in a browser against `lowmail demo` started on its own ports with an empty data folder.
