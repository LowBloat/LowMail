<p align="center">
  <img src="packaging/icons/128x128@2x.png" alt="LowMail logo" width="112">
</p>

<h1 align="center">LowMail</h1>

<p align="center">
  A light e-mail client for your own mail server.<br>
  On the desktop (Windows, Linux, macOS) and in the browser, as a Roundcube replacement.
</p>

<p align="center">
  <a href="#download">Download</a>
  · <a href="#run-the-webmail">Webmail</a>
  · <a href="#desktop-and-android-apps">Desktop and Android</a>
  · <a href="#features">Features</a>
  · <a href="#how-it-works">How it works</a>
  · <a href="#development">Development</a>
  · <a href="https://lowbloat.app/en/produtos/lowmail/">Website</a>
  · <a href="docs/roundcube.pt-BR.md">Substituir o Roundcube (pt-BR)</a>
</p>

<p align="center">
  <img src="docs/screenshot.png" alt="LowMail on Windows with sample mail: folders and labels on the left, the inbox in the middle, and an open message with two attachments on the right" width="900">
</p>

---

LowMail talks to any standard mail server: **IMAP** to read, **SMTP** (submission) to send and **ManageSieve** for server-side filters and the vacation reply. There is no LowMail-specific server component and nothing to change on your mail server: point it at the same hosts and ports your users already use.

One Go engine (`internal/service` and the packages under it) does all the mail work. The same Svelte interface runs in two shells:

| | Webmail (`lowmail`) | Desktop (`LowMail`) |
| --- | --- | --- |
| Shell | Go web server, one binary or one container | [Wails 3](https://v3.wails.io/) app |
| Sign-in | E-mail and password of the mail server, per browser session | Several accounts, passwords in the OS credential store |
| Local data | Preferences, identities and contacts per user in SQLite | The same, on the computer |
| New mail | IMAP IDLE pushed to the browser (Server-Sent Events) | IMAP IDLE, native notifications |

## Download

Every [release](https://github.com/LowBloat/LowMail/releases/latest) has:

| System | Files |
| --- | --- |
| Windows | `windows-x64-setup.exe` (installer), `windows-x64-portable.zip` |
| macOS 13 or later (Apple Silicon and Intel) | `macos-universal.dmg` |
| Linux | `linux-x64.AppImage`, `linux-x64.deb`, `linux-x64.rpm`, `linux-x64-portable.tar.gz` |
| Arch Linux | `linux-x86_64.pkg.tar.zst` (`sudo pacman -U`), or the `PKGBUILD` |
| Android | `android-universal.apk` |
| Webmail server | `webmail-linux-x64.tar.gz`, `webmail-linux-arm64.tar.gz`, or `ghcr.io/lowbloat/lowmail` |

`SHA256SUMS` lists every file's checksum, and each file has a build provenance attestation (`gh attestation verify <file> --repo LowBloat/LowMail`). The macOS app is not notarized: open it the first time with right click → **Open**.

## Features

- **Mail**: folder tree with unread counters and quota, three layouts (reading pane right, below or full screen), a virtual list that scrolls through tens of thousands of messages, multiple selection, drag and drop to folders, flags, read/unread, move and copy, archive, spam/not spam (`$Junk`), delete to Trash, empty folder, keyboard shortcuts (`?` lists them).
- **Search**: sender, recipients, subject, body or everything; unread, flagged, answered; date range; in the folder or **in every folder**; server-side sorting (IMAP SORT) by date, arrival, sender, recipient, subject or size.
- **Local copy and offline** (on by default in the apps, `LOWMAIL_CACHE` on the web): lists and searches answer at once from a local copy with a full-text index, then follow the server, which is synchronized incrementally (IMAP CONDSTORE/QRESYNC when offered); in the apps, mail already seen stays readable and searchable without a connection (changes wait for the connection to come back). Size limit and clearing in Settings › General.
- **Reading**: HTML sanitized on the server and shown in a sandboxed frame with its own Content-Security-Policy; **remote images blocked** until allowed (once, or always for a sender); inline images; attachments to preview, open or save; read-receipt requests; **one-click unsubscribe** (RFC 8058: LowMail sends the request itself, or the unsubscribe e-mail through your account, after you confirm, and remembers the lists you left); all headers, raw source, `.eml` download, print.
- **Trust signals**: an SPF / DKIM / DMARC badge from your server's `Authentication-Results`, with a warning when the sender could not be confirmed; warnings for display names that show another address and for lookalike domains of people you know (homographs, `examp1e.com`); a note when replies go to another domain; links whose text shows one site but open another are marked and ask before opening; tracking pixels are counted and stay blocked even when images are shown.
- **Search operators** typed in the search box, with autocomplete: `from:` `to:` `cc:` `subject:` `body:` `has:attachment` `is:unread|read|flagged|unflagged|answered|unanswered` `before:` `after:` `on:` (YYYY-MM-DD or dd/mm/yyyy) `older_than:`/`newer_than:` (7d, 2w, 3m, 1y) `larger:`/`smaller:` (10k, 5M) `in:<folder>`/`in:all` `label:<name>`, `"quoted phrases"`, `-negation`, `OR` and parentheses. The filter panel and the text stay in sync. **Saved searches** appear under the folders.
- **Conversations** (optional, Settings › Reading, the list header or the palette): one row per conversation with its participants ("me" for you), message count, latest date and unread, flag and attachment marks; expand it in the list (→ / ←) or open it to read the whole conversation, your replies in Sent included. Actions on the row (read, flag, move, archive, delete…) apply to all its messages in the folder; searches are grouped too. Grouping uses the server's IMAP `THREAD=REFERENCES` when offered, else Message-ID / In-Reply-To / References in LowMail.
- **Writing**: rich text (Tiptap editor: sizes and headings, colours, lists, indent, quotes, alignment, links with Ctrl+K, inline images, all as inline styles recipients see; quoted mail kept exactly as it was and still editable; pasted HTML cleaned) or plain text, reply / reply all / forward inline or as attachment / edit as new, quotes in the reader's language, drafts saved on the server (autosave), attachments by picker or drag and drop, images pasted into the text, address suggestions from contacts and past recipients, Cc/Bcc, priority, read receipt, checks for a missing subject or a forgotten attachment, **undo send** (the message waits 5 to 30 seconds in the engine's outbox, so closing the tab or window neither loses it nor sends it early; undo reopens it as it was).
- **Calendar invitations**: invitations, updates, cancellations and answers (`text/calendar` parts and `.ics` files) shown as a card with the time in your zone (and the organizer's when it differs), place, organizer, attendees and their answers, and the recurrence in words; answer Yes / Maybe / No with an optional note, sent to the organizer as an iTIP REPLY from the invited identity and remembered; download the `.ics`.
- **Screener** (opt-in): mail from first-time senders waits in a Screener folder, grouped by sender, until you allow them (to the inbox, and later mail stays there) or block them (to Spam, and later mail too), with undo. Contacts, people you wrote to, mailing lists, replies to your messages and everyone already in the inbox are let through; mail is never deleted.
- **Labels**: coloured labels kept on the server as IMAP keywords (several per message, `L` to pick), listed beside the folders, searched with `label:`; renaming never touches the messages.
- **Snooze** (`B`): presets (later today, tomorrow, this weekend, next week) or any time; the message waits in a Snoozed folder and comes back unread, on top. The wake time is kept by LowMail, not the mail server: on the web it comes back while you are signed in (otherwise at the next sign-in), on the desktop while the app runs.
- **Schedule send**: pick a time in the editor; the message waits in LowMail (with its files) under **Scheduled**, where it can be moved to another time or taken back to the editor. The desktop sends it even after a restart; the web sends it while you are signed in, or at the next sign-in.
- **Follow-up reminders**: "Remind me if nobody replies" in the editor (in 1, 3 or 7 days, or any time) and "Remind me about this" on any message, which stays where it is. A reply drops the reminder; otherwise it shows up in **Follow up** with a count and a notification (Web Push too, when on). Checked with the same rule as scheduled sending.
- **All inboxes** (desktop, two or more accounts): the inboxes of every account in one list by date, each row marked with its account, plus **All flagged**; replies, moves and other actions go to the message's own account, and the rail badge and tray show the unread mail of every account.
- **Identities**: several From addresses with their own HTML signature, reply-to and automatic Bcc; replies use the identity the message was sent to.
- **Contacts**: address book with groups, collected addresses, vCard import and export, CSV import (Roundcube, Gmail, Outlook).
- **Calendars and contact sync (CalDAV / CardDAV)**: Settings › Calendars finds the server's calendars and address books (the address you give, the server's `/.well-known` addresses or DNS SRV records) with your mail password. Contacts sync both ways in the background (incremental with `sync-collection`, else by ETag; when both sides changed a contact the server's copy wins and yours is kept as a second contact). The **Agenda** shows the calendars by month or as a list, with events to add, edit and delete (recurring events: title, place and notes). Accepting an invitation puts it in your default calendar, declining takes it out, and a card shows when an invitation is already in your agenda.
- **Server filters (ManageSieve)**: rules on sender, recipients, subject, body, any header or size, with move, copy, mark as read, flag, forward, delete or reject; the **vacation reply** with dates. Filters run on the server, with LowMail closed.
- **Folders**: create, rename, move, delete, show or hide (subscriptions); Sent, Drafts, Trash, Spam and Archive found through SPECIAL-USE or common names in English, Portuguese and Vietnamese, `INBOX.` namespaces (Courier, cPanel) shown as top level.
- **Command palette** (`Ctrl+K`, `⌘K` on macOS): fuzzy search over every action — write, go to any folder (with unread counts), contacts or a settings page, search the mail, switch theme, density or reading pane, reply, archive, move to a folder, mark, print, view source, switch account — with each command's shortcut, and recently used commands first.
- **Webmail as an app**: a service worker keeps the interface (never mail or the API) so it opens at once, shows an offline screen without a network and offers "Reload" when a new version is deployed; **notifications with the tab closed** (Web Push, opt-in per browser, with or without sender and subject) while your session lasts.
- **OpenPGP** (Settings › OpenPGP): PGP/MIME (RFC 3156) and inline messages are decrypted and their signatures checked when opened, with a badge beside the SPF/DKIM/DMARC pills ("Encrypted", "Signed by … (verified)", unknown key, bad signature). Sign and Encrypt toggles per message (encrypting needs a key for every recipient and names the missing ones; attachments travel inside the encrypted part), an optional "sign every new message", and **Autocrypt** Level 1: your key goes out in an `Autocrypt` header and correspondents' keys are learned from theirs. Generate an Ed25519/Curve25519 key for an identity or import yours, export the public key or attach it to a message; correspondents' keys come from `.asc` attachments, Autocrypt, a WKD lookup or pasting. Keys are unlocked with their passphrase for the session and lock again after a chosen idle time. Built on [Go OpenPGP](https://github.com/ProtonMail/go-crypto) (pure Go, no C crypto library).
- **AI assistant** (optional, off until turned on in Settings › AI assistant): summarize a message or a whole conversation (bullets, action items, dates), draft a reply or a new message from a short instruction, rewrite a selection (shorter, more formal, friendlier, fixed grammar) and turn a description into search operators. Each answer is shown for review — inserted in the editor or put in the search box, never sent or run by itself. Anthropic (Claude) by default, or any OpenAI-compatible endpoint (a local model on the desktop); mail leaves LowMail only when you press an AI action. Also in the palette.
- **Sign in with Google, Microsoft or an OpenID provider** (OAuth 2.0 with PKCE; the mail servers get the token through SASL XOAUTH2 or OAUTHBEARER): on the web when the administrator turns providers on, in the apps for any account (Gmail and Outlook addresses are recognised by domain or MX and get their servers filled in). Password sign-in stays as it was.
- **Interface**: Portuguese (Brazil), English and Vietnamese (Tiếng Việt), light and dark themes, compact or comfortable density, phone layout, LowBloat design built with [@codeatlasdev/ui](https://ui.codeatlas.com.br/).

## Run the webmail

With Docker Compose, edit the `LOWMAIL_*` variables in [`compose.yaml`](compose.yaml) and run:

```sh
docker compose up -d --build
```

Open `http://<server>:8480` and sign in with an e-mail address and its password. Put it behind your HTTPS reverse proxy (see [docs/roundcube.pt-BR.md](docs/roundcube.pt-BR.md) for Nginx and Caddy examples) and keep `LOWMAIL_SECURE_COOKIES=true`.

Without Docker, build the interface and the server, then run the binary:

```sh
bun install && bun run build
CGO_ENABLED=0 go build ./cmd/lowmail
LOWMAIL_IMAP_HOST=mail.example.com LOWMAIL_DOMAIN=example.com ./lowmail serve
```

### Check an account before going live

`lowmail check` signs in with one account and runs what the webmail does: folders and their roles, the inbox list, reading, search, sorting, quota, a temporary folder, a draft (both removed afterwards), the filters (read only) and the SMTP sign-in. `--send-to` also sends one test message. It asks for the password without echo (or reads `LOWMAIL_CHECK_PASSWORD`) and uses the same `LOWMAIL_*` settings as the server:

```sh
docker compose run --rm -it lowmail check user@example.com --send-to user@example.com
```

### Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `LOWMAIL_IMAP_HOST` | `localhost` | IMAP server. `{domain}` is replaced by the domain of the address signing in (`mail.{domain}`). |
| `LOWMAIL_IMAP_PORT` / `_SECURITY` | `993` / `tls` | `tls`, `starttls` or `none` (143 for STARTTLS). |
| `LOWMAIL_SMTP_HOST` | IMAP host | Submission server. |
| `LOWMAIL_SMTP_PORT` / `_SECURITY` | `587` / `starttls` | `465` with `tls`. |
| `LOWMAIL_SMTP_AUTH` | `true` | Sign in to the SMTP server; `false` for relays that trust the network. |
| `LOWMAIL_SIEVE` | `true` | Filters and vacation reply through ManageSieve. |
| `LOWMAIL_SIEVE_HOST` / `_PORT` / `_SECURITY` | IMAP host / `4190` / `starttls` | |
| `LOWMAIL_DOMAIN` | | Domain added to user names typed without `@`. |
| `LOWMAIL_ALLOWED_DOMAINS` | any | Comma-separated domains allowed to sign in. Set it whenever a host uses `{domain}`. |
| `LOWMAIL_LOGIN_LOCAL_PART` | `false` | Sign in to the servers with the part before `@` instead of the full address. |
| `LOWMAIL_ACCEPT_INVALID_CERTS` | `false` | Accept a self-signed certificate on the mail servers. |
| `LOWMAIL_LISTEN` | `0.0.0.0:8480` | Address and port of the web server. |
| `LOWMAIL_DATA_DIR` | `data` | Folder of `lowmail.db`: preferences, identities, contacts, scheduled messages with their attachments, OpenPGP keys and synced calendars. Mail too with `LOWMAIL_CACHE`. Never passwords. |
| `LOWMAIL_SESSION_MINUTES` | `240` | Idle time before a session ends (an open tab keeps it alive). |
| `LOWMAIL_SECURE_COOKIES` | from `X-Forwarded-Proto` | `true` behind HTTPS. |
| `LOWMAIL_TRUST_PROXY` | `false` | Use `X-Forwarded-For` for the sign-in rate limit. |
| `LOWMAIL_IMAP_CONNECTIONS` | `3` | IMAP connections per signed-in user. |
| `LOWMAIL_PRODUCT_NAME` | `LowMail` | Name on the sign-in page and in the title. |
| `LOWMAIL_PUSH` | `true` | Notifications with the tab closed (Web Push). Needs HTTPS (or `localhost`) and outgoing HTTPS to the browsers' push services. |
| `LOWMAIL_PUSH_CONTACT` | `postmaster@` + `LOWMAIL_DOMAIN` | `mailto:` or `https:` contact sent to push services (VAPID `sub`). |
| `LOWMAIL_AI` | `true` | Offer the AI assistant (each user still turns it on and brings a key). `false` hides it. |
| `LOWMAIL_AI_PROVIDER` | — | `anthropic` or `openai`: a provider of the server's that users may choose without a key of their own, with `LOWMAIL_AI_API_KEY`, `LOWMAIL_AI_MODEL` and `LOWMAIL_AI_BASE_URL` (required for `openai`). |
| `LOWMAIL_AI_PRIVATE_URLS` | `false` | Let users point the assistant at private addresses and plain `http:` (a model on the server's network). |
| `LOWMAIL_CACHE` | `off` | A local copy of each user's mail for instant lists and search: `on` (kept in `<data dir>/cache` between sessions) or `session` (deleted at sign-out and when the session ends). See Security. |
| `LOWMAIL_DAV` | `true` | Offer calendars and contact sync (CalDAV / CardDAV) in Settings › Calendars. `false` hides it. |
| `LOWMAIL_DAV_URL` | — | The CalDAV / CardDAV server for every user (may be a private address); sync is then on by default. Without it, users give an address or LowMail looks for one from their mail domain. |
| `LOWMAIL_DAV_PRIVATE_URLS` | `false` | Let users point sync at private addresses and plain `http:`. |
| `LOWMAIL_LOG` | `info` | Log level (`debug` for more detail). For problems with the mail servers, run `lowmail check`. |
| `LOWMAIL_OAUTH` | — | Sign-in providers shown on the sign-in page: `google`, `microsoft` and/or `generic`, comma-separated. Needs `LOWMAIL_PUBLIC_URL`. See below. |
| `LOWMAIL_PUBLIC_URL` | — | The address users open (`https://mail.example.com`); the providers send them back to `<it>/api/oauth/callback`. |
| `LOWMAIL_OAUTH_<P>_CLIENT_ID` / `_CLIENT_SECRET` | — | The app registration of provider `<P>` (`GOOGLE`, `MICROSOFT`, `GENERIC`). Keep the secret in the environment or a secrets file, never in the repository. |
| `LOWMAIL_OAUTH_<P>_NAME` / `_SCOPES` | provider's | Button text and scopes (space-separated) to override. |
| `LOWMAIL_OAUTH_MICROSOFT_TENANT` | `common` | A tenant ID or `organizations` to limit Microsoft sign-ins. |
| `LOWMAIL_OAUTH_GENERIC_ISSUER` | — | OpenID issuer of the generic provider (endpoints from its discovery document), or `LOWMAIL_OAUTH_GENERIC_AUTH_URL` and `_TOKEN_URL`. `LOWMAIL_OAUTH_GENERIC_MAIL_SCOPES` lists the scopes the mail server needs (checked at sign-in). |

### Sign in with Google or Microsoft

Users of Gmail / Google Workspace and Outlook.com / Microsoft 365 sign in at their provider; LowMail then signs in to `imap.gmail.com` and `smtp.gmail.com`, or `outlook.office365.com` and `smtp.office365.com`, with the token. Accounts of a generic provider use the `LOWMAIL_IMAP_*` / `LOWMAIL_SMTP_*` servers, which must accept XOAUTH2 or OAUTHBEARER (Dovecot `oauth2`, Stalwart…). The address comes from the provider's ID token and must pass `LOWMAIL_ALLOWED_DOMAINS`.

- **Google**: in Google Cloud console, create an OAuth client of type *Web application* with the redirect URI `https://<your host>/api/oauth/callback`, add the scope `https://mail.google.com/` to the consent screen, and set `LOWMAIL_OAUTH=google`, `LOWMAIL_OAUTH_GOOGLE_CLIENT_ID` and `LOWMAIL_OAUTH_GOOGLE_CLIENT_SECRET`. While the app is in testing, only listed test users can sign in.
- **Microsoft**: in Microsoft Entra, register an app with a *Web* redirect URI `https://<your host>/api/oauth/callback`, add the delegated permissions `IMAP.AccessAsUser.All`, `SMTP.Send`, `offline_access`, `openid`, `email`, create a client secret and set `LOWMAIL_OAUTH=microsoft` with its client ID and secret. Mailboxes need IMAP and authenticated SMTP turned on.

The sign-in is the authorization-code flow with PKCE (S256), a random `state` and an OpenID `nonce`, all bound to a pre-session cookie (`HttpOnly`, `SameSite=Lax` so it comes back with the provider's redirect) that works once, within ten minutes. **The refresh token lives only in the memory of the user's session**, like a password: it is never written to disk, put in a cookie or a URL, or logged, and it is gone when the session ends or the server restarts (the user then signs in at the provider again). The session itself is the same as with a password (`SameSite=Strict` cookie, CSRF header, idle timeout). SMTP uses XOAUTH2 only; IMAP and ManageSieve prefer OAUTHBEARER.

The demo server (`bun run server`) with `LOWMAIL_DEMO_OAUTH=1` adds a stub provider for the demo accounts.

### Security

- Passwords are never written to disk on the server: they stay in the memory of the signed-in session and are gone when it ends or the server restarts.
- Session cookies are random, `HttpOnly` and `SameSite=Strict`; state-changing requests also need a custom header, so other sites cannot forge requests.
- Failed sign-ins are rate limited per address and per IP.
- Sign-in with a provider (`LOWMAIL_OAUTH`) uses PKCE, `state` and `nonce`; the refresh token is kept in the session's memory only, never in a cookie, URL, log or on disk. Client secrets come from the environment.
- Message HTML is rebuilt from an allowlist of elements and attributes (no scripts, forms or event handlers), its styles lose remote images and imports, and it is then shown in a sandboxed frame whose Content-Security-Policy allows no scripts, and no remote content unless the reader allows it.
- Web Push only sends while the user has a session (the server needs the password to watch the inbox): closing the tab keeps them coming until the session expires (`LOWMAIL_SESSION_MINUTES` after the last activity); signing out stops them on that browser. Pushes are encrypted for the browser (RFC 8291) and signed with a VAPID key the server creates in `lowmail.db`; subscriptions only reach public HTTPS push services.
- The AI assistant sends mail to the provider only when the user presses an AI action. Users' API keys are kept in `lowmail.db` (the desktop: the system credential store), never returned to the page or logged, and only sent to the provider and address they were saved for; by default only public HTTPS addresses are reached, without proxies or redirects. Mail is given to the model as fenced, untrusted data, and its answers are shown as text for the user to review.
- With `LOWMAIL_CACHE` off (the default) no mail is written to the server's disk. With it on, message summaries, the messages users opened and an index of their text are stored unencrypted in the data folder: protect it like the mail server's own storage, or use `session` so copies only exist while users are signed in. Users can turn their copy off or clear it.
- Calendar and contact sync uses the signed-in mail password and only talks to the server found for the account, on the same site as the address it started from (no redirects elsewhere). Users can only name public addresses unless `LOWMAIL_DAV_PRIVATE_URLS` is on; the admin's `LOWMAIL_DAV_URL` may be private. Synced events and contacts are kept in `lowmail.db`.
- OpenPGP secret keys are stored in `lowmail.db` only as OpenPGP exports them protected by their passphrase (S2K; a key imported without one is protected before it is stored); passphrases are never stored or logged. **Trust model on the web:** decrypting and signing happen on the server, so an unlocked key lives in the server's memory for the user's session (never on its disk) until it is locked, its idle time passes, the user signs out or the session ends — users trust whoever runs the server, as the settings page says. The desktop app keeps unlocked keys in its own memory. Decrypted mail is never written to disk: the local copy keeps encrypted messages as fetched and does not index their text, and responses carrying it are `no-store`. Autocrypt keys are only learned from messages whose SPF/DKIM/DMARC check did not fail and that carry no trust warning, never replace a key imported by hand, from an attachment or WKD, and say who keeps sending, not who someone is (compare fingerprints for that). WKD lookups go through the same guard as other outgoing requests (public HTTPS only).
- Downloads are served as attachments with `nosniff` and a sandbox policy; previews are limited to images, PDF, text, audio and video.

## Desktop and Android apps

The apps are Wails 3 builds of the same interface, shown by the system's own webview:

```sh
bun install && bun run build
go build -tags production -ldflags="-s -w -H windowsgui" .   # Windows
go build -tags production .                                  # macOS (needs Xcode's command line tools)
go build -tags production,gtk3 .                             # Linux (needs GTK 3 and WebKitGTK 4.1)
bash .github/scripts/android_build.sh release                # Android (needs JDK 17, the SDK and the NDK)
```

The scripts in `packaging/` make the release files from those: the Windows setup, the macOS app and disk image, the Linux packages.

The first start asks for the e-mail address and password; LowMail tries the usual host names (`imap.`, `mail.`, `smtp.`, the domain and its MX hosts) and ports, keeps the first server whose certificate is valid, checks the sign-in on IMAP and SMTP, and lets you adjust everything under **Server settings**. Passwords go to the Windows Credential Manager, the macOS Keychain or the Secret Service on Linux; on Android, to the app's private storage.

Instead of a password, an account can **sign in with Google, Microsoft or an OpenID provider**: the system browser opens the provider's page and comes back to LowMail on `http://127.0.0.1:<random port>/callback` (PKCE and `state` checked). The refresh token is kept where the password would be; access tokens stay in memory and are renewed before they expire. The Google and Microsoft buttons appear in builds given an app registration through the environment at build or run time: `LOWMAIL_GOOGLE_CLIENT_ID` and `LOWMAIL_GOOGLE_CLIENT_SECRET` (a Google *Desktop app* client, whose secret Google does not treat as confidential), `LOWMAIL_MICROSOFT_CLIENT_ID` (an Entra app with the *Mobile and desktop* redirect URI `http://127.0.0.1`, any port; optionally `LOWMAIL_MICROSOFT_TENANT`). A generic provider is entered per account (issuer, client ID of a public client, scopes).

Installed desktop copies (Windows installers, the macOS app, AppImage, .deb and .rpm) update themselves from signed GitHub releases: the update downloads in the background and a restart installs it (.deb and .rpm ask for the administrator password). The Arch package and portable copies show when a new version exists.

## How it works

```
main.go                  the desktop and Android app
cmd/lowmail              the webmail server: serve, check, healthcheck; demo with the build tag `demo`
cmd/lowmail-testserver   the test mail server as a program

internal/service         the mail client both shells run: accounts, methods the interface calls,
                         synchronization, timers, outbox, screener, labels, calendars
internal/imap, smtp,     the protocols: IMAP (pool, SORT / SEARCH, IDLE, CONDSTORE), submission,
  sieve, dav, oauth      ManageSieve, CalDAV / CardDAV, OAuth 2.0
internal/mailparse,      reading and writing messages, cleaning their HTML, OpenPGP
  compose, sanitize, pgp
internal/store, cache    SQLite: preferences and contacts; the local copy of the mail
internal/server          web server: sessions, CSRF, uploads, downloads, SSE, Web Push
internal/desktop         window, tray, credential store, native dialogs, links
internal/updater         signed updates of the installed apps
internal/testserver      in-memory IMAP / SMTP / ManageSieve / CalDAV / CardDAV server
internal/webui           the built interface, embedded in both programs
src                      Svelte 5 interface (both shells)
packaging                installers, packages and the Android project
```

The interface calls one function, `Client.Dispatch(method, params)`, as `POST /api/rpc/<method>` on the web and through the `rpc` command on the desktop, so both run exactly the same code. More in [docs/architecture.md](docs/architecture.md).

## Development

Requirements: [Go](https://go.dev/dl/) (the version in `go.mod`), [Bun](https://bun.sh) 1.4 or later, and on Linux the GTK 3 and WebKitGTK 4.1 development packages (`libgtk-3-dev libwebkit2gtk-4.1-dev` on Debian and Ubuntu).

```sh
bun install
bun run build      # the interface; the Go programs embed it
bun run server     # demo webmail with a built-in test mail server on http://127.0.0.1:8480
bun run dev        # interface with hot reload on http://127.0.0.1:1430 (proxies /api to :8480)
bun run app        # desktop app, with hot reload of the interface
```

Demo accounts: `alice@lowmail.test` / `alice` and `bob@lowmail.test` / `bob` (the demo server listens on IMAP 1143, SMTP 1025 and ManageSieve 4190 without TLS, plus CalDAV / CardDAV on `http://127.0.0.1:5232/`, so the desktop app can use it too; `LOWMAIL_DEMO_IMAP_PORT`, `LOWMAIL_DEMO_SMTP_PORT`, `LOWMAIL_DEMO_SIEVE_PORT` and `LOWMAIL_DEMO_DAV_PORT` change them, `0` picks a free port). The demo inbox of alice has OpenPGP messages from bob (encrypted, signed, a tampered signature, an inline block and his public key): import alice's demo key `internal/testserver/pgpdemo/alice.sec.asc` in Settings › OpenPGP with the demo passphrase `lowmail-demo`.

`bun run app` opens the accounts of an installed LowMail. To keep a test copy apart, set `LOWMAIL_DATA_DIR` (its folder), `LOWMAIL_WEBVIEW_DATA` (the webview's, on Windows) and `LOWMAIL_KEYRING_SERVICE` (the name its passwords are kept under). With `LOWMAIL_LINKS_FILE`, links are written to that file instead of opened in the browser.

Checks:

```sh
go test ./...      # engine against the test mail server, web server over HTTP, desktop app
go vet ./...
bun run check      # svelte-check
bun run lint:ui    # design system guard (@codeatlasdev/ui tokens, no raw colors or sizes)
bun run test       # interface units; translations complete in every language
```

On Linux, add `-tags gtk3` to the `go` commands (or set `GOFLAGS=-tags=gtk3`): without it Wails builds for GTK 4.

Browser tests (Playwright, in `e2e/`) sign in, read, reply, send with attachments, search, move, flag, change settings, add contacts and filter rules in the webmail, against a fresh demo server on port 18480 (mail server on 11143, 11025 and 14190, CalDAV / CardDAV on 15232):

```sh
bun run build
bunx playwright install chromium   # once; or E2E_CHANNEL=chrome / msedge to use an installed browser
bun run e2e                        # builds the demo server first
```

## License

[AGPL-3.0-only](LICENSE), with the work of others listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). A LowBloat product.
