//! Types shared by the engine, the web server, the desktop app and the UI
//! (serialized in camelCase; see `src/lib/types.ts`).

use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub enum Security {
    /// TLS from the first byte (IMAPS 993, SMTPS 465).
    #[default]
    Tls,
    /// Plain connection upgraded with STARTTLS (IMAP 143, submission 587, Sieve 4190).
    StartTls,
    /// No encryption. Only for local test servers.
    None,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Endpoint {
    pub host: String,
    pub port: u16,
    #[serde(default)]
    pub security: Security,
    /// Accept self-signed or otherwise invalid certificates.
    #[serde(default)]
    pub accept_invalid_certs: bool,
}

/// How to reach and sign in to one mailbox.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct AccountConfig {
    pub id: String,
    /// Shown in the account list ("Work", "Personal").
    #[serde(default)]
    pub label: String,
    /// Display name used for the default identity.
    #[serde(default)]
    pub name: String,
    pub email: String,
    /// Sign-in name; usually the e-mail address.
    pub username: String,
    pub imap: Endpoint,
    pub smtp: Endpoint,
    /// ManageSieve (filters and vacation); `None` turns those features off.
    #[serde(default)]
    pub sieve: Option<Endpoint>,
    /// The SMTP server signs in with the same credentials (almost always true).
    #[serde(default = "yes")]
    pub smtp_auth: bool,
}

fn yes() -> bool {
    true
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum FolderRole {
    Inbox,
    Sent,
    Drafts,
    Trash,
    Junk,
    Archive,
    /// Where snoozed messages wait (see `snooze.rs`).
    Snoozed,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Folder {
    /// Name on the server (modified UTF-7); the folder's identity.
    pub path: String,
    /// Last segment, decoded.
    pub name: String,
    /// Full path, decoded, segments joined by `delimiter`.
    pub display_path: String,
    /// Path of the parent folder, if any.
    pub parent: Option<String>,
    pub delimiter: Option<String>,
    pub depth: usize,
    pub role: Option<FolderRole>,
    pub subscribed: bool,
    pub selectable: bool,
    pub can_have_children: bool,
    pub total: u32,
    pub unread: u32,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Address {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    pub email: String,
}

impl Address {
    pub fn new(name: Option<String>, email: impl Into<String>) -> Self {
        Self { name: name.filter(|n| !n.trim().is_empty()), email: email.into() }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct Flags {
    pub seen: bool,
    pub flagged: bool,
    pub answered: bool,
    pub forwarded: bool,
    pub draft: bool,
    pub deleted: bool,
    pub junk: bool,
    /// Other keywords (labels), as stored on the server.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub keywords: Vec<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub enum Priority {
    High,
    #[default]
    Normal,
    Low,
}

/// One row of the message list.
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MessageSummary {
    pub uid: u32,
    pub folder: String,
    pub message_id: Option<String>,
    pub subject: String,
    pub from: Vec<Address>,
    pub to: Vec<Address>,
    pub cc: Vec<Address>,
    /// Milliseconds since the epoch (sent date, else arrival).
    pub date: i64,
    pub size: u32,
    pub flags: Flags,
    pub has_attachments: bool,
    pub priority: Priority,
    pub in_reply_to: Option<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub references: Vec<String>,
    pub list_unsubscribe: bool,
    /// Snoozed until a time, or back from snooze (filled from the store).
    #[serde(default, skip_deserializing, skip_serializing_if = "Option::is_none")]
    pub snooze: Option<SnoozeMark>,
}

/// A message LowMail snoozed: waiting in the Snoozed folder until `until`,
/// or `back` in its folder since `until`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SnoozeMark {
    /// Wake time, in milliseconds since the epoch.
    pub until: i64,
    pub back: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub enum SortField {
    #[default]
    Date,
    Arrival,
    From,
    To,
    Subject,
    Size,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Sort {
    #[serde(default)]
    pub field: SortField,
    #[serde(default = "yes")]
    pub descending: bool,
}

impl Default for Sort {
    /// Newest first.
    fn default() -> Self {
        Sort { field: SortField::Date, descending: true }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub enum SearchScope {
    /// Sender, recipients and subject.
    #[default]
    Headers,
    From,
    To,
    Subject,
    Body,
    /// Headers and body.
    Everything,
}

/// What the message list shows. Empty means every message.
#[derive(Debug, Clone, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct Filter {
    #[serde(default)]
    pub text: String,
    #[serde(default)]
    pub scope: SearchScope,
    #[serde(default)]
    pub unread: bool,
    #[serde(default)]
    pub flagged: bool,
    #[serde(default)]
    pub answered: bool,
    #[serde(default)]
    pub unanswered: bool,
    /// Dates as `YYYY-MM-DD`, inclusive.
    #[serde(default)]
    pub since: Option<String>,
    #[serde(default)]
    pub before: Option<String>,
    /// Size in bytes.
    #[serde(default)]
    pub larger: Option<u32>,
    /// Search operators typed in the search box (`from:ana -is:read`),
    /// parsed by the interface; ANDed with the fields above.
    #[serde(default)]
    pub query: Option<Query>,
}

impl Filter {
    pub fn is_empty(&self) -> bool {
        self.text.trim().is_empty()
            && !self.unread
            && !self.flagged
            && !self.answered
            && !self.unanswered
            && self.since.is_none()
            && self.before.is_none()
            && self.larger.is_none()
            && self.query.is_none()
    }
}

/// A search expression: any combination of terms with AND, OR and NOT.
/// Built by `src/lib/search-query.ts` from the text of the search box.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "camelCase")]
pub enum Query {
    And {
        terms: Vec<Query>,
    },
    Or {
        terms: Vec<Query>,
    },
    Not {
        term: Box<Query>,
    },
    /// Words without an operator, matched in the filter's `scope`.
    Text {
        value: String,
    },
    From {
        value: String,
    },
    To {
        value: String,
    },
    Cc {
        value: String,
    },
    Subject {
        value: String,
    },
    Body {
        value: String,
    },
    /// Has files attached (the paperclip of the list).
    HasAttachment,
    Unread,
    Read,
    Flagged,
    Unflagged,
    Answered,
    Unanswered,
    /// Dates as `YYYY-MM-DD`. `before` is exclusive, `after` inclusive.
    Before {
        date: String,
    },
    After {
        date: String,
    },
    On {
        date: String,
    },
    /// Sizes in bytes.
    Larger {
        bytes: u64,
    },
    Smaller {
        bytes: u64,
    },
    /// Has the IMAP keyword `value` (a label, `label:<name>`).
    Keyword {
        value: String,
    },
}

/// Colours a label can have (tokens `--lm-label-<colour>` in the interface).
pub const LABEL_COLORS: [&str; 8] = ["slate", "crimson", "amber", "emerald", "cyan", "ocean", "violet", "rose"];

/// A label: an IMAP keyword with a name and a colour, kept in the store so
/// renaming never touches the messages.
#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Label {
    #[serde(default)]
    pub id: String,
    pub name: String,
    /// The keyword on the server (`$label_work`); set by the engine.
    #[serde(default)]
    pub keyword: String,
    /// One of [`LABEL_COLORS`].
    #[serde(default)]
    pub color: String,
}

/// The labels of an account and whether the server takes new keywords
/// (`\*` in PERMANENTFLAGS).
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct LabelState {
    pub labels: Vec<Label>,
    pub can_create: bool,
}

/// A message scheduled to be sent at a date and time (`scheduled.rs`).
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ScheduledItem {
    pub id: String,
    /// When it goes out, in milliseconds since the epoch.
    pub send_at: i64,
    pub status: OutboxStatus,
    pub subject: String,
    /// Every recipient (To, Cc and Bcc).
    pub recipients: Vec<Address>,
    /// Number of attached files.
    pub files: u32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<crate::error::Error>,
}

/// A search the user named, shown under the folders.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SavedSearch {
    #[serde(default)]
    pub id: String,
    pub name: String,
    /// The text of the search box, operators included.
    pub query: String,
    #[serde(default)]
    pub scope: SearchScope,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct MessagePage {
    pub folder: String,
    pub uid_validity: u32,
    /// Messages matching the filter.
    pub total: u32,
    pub offset: u32,
    pub items: Vec<MessageSummary>,
    /// Every UID matching the filter, in list order, so the UI can select all
    /// and move through the list without loading every row.
    pub uids: Vec<u32>,
    /// Grouped by conversation (`messages.list` with `group`): the UIDs of
    /// each conversation, conversations and their messages in list order;
    /// `uids` is these lists one after another.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub threads: Option<Vec<Vec<u32>>>,
    /// Built from the local cache (`cache.rs`), not from the server: what
    /// was saved last time, shown while the server's answer comes.
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub cached: bool,
    /// The server could not be reached: the page is the saved mail.
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub offline: bool,
}

/// Search results of every folder grouped by conversation: indexes into
/// `items`, in the order of each conversation's first message there.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct GroupedResults {
    pub items: Vec<MessageSummary>,
    pub threads: Vec<Vec<u32>>,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AttachmentInfo {
    /// Index of the part inside the message; stable for the same message.
    pub part: String,
    pub filename: String,
    pub content_type: String,
    pub size: u64,
    /// Shown inside the body (cid: image) rather than as a file.
    pub inline: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub content_id: Option<String>,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Message {
    #[serde(flatten)]
    pub summary: MessageSummary,
    pub reply_to: Vec<Address>,
    pub bcc: Vec<Address>,
    /// Sanitized HTML document for a sandboxed frame, when the message has
    /// HTML or the text was converted to it.
    pub html: Option<String>,
    pub text: Option<String>,
    /// The original contains remote images or styles that were blocked.
    pub remote_content: bool,
    pub attachments: Vec<AttachmentInfo>,
    /// `Disposition-Notification-To`: the sender asked for a read receipt.
    pub receipt_to: Option<Address>,
    /// `List-Unsubscribe` header value (`<mailto:...>, <https://...>`).
    pub unsubscribe: Option<String>,
    /// One-click unsubscribe (RFC 8058) is offered:
    /// `List-Unsubscribe-Post: List-Unsubscribe=One-Click`.
    pub unsubscribe_post: bool,
    /// How unsubscribing works for this message, when it offers it.
    pub unsubscribe_info: Option<UnsubscribeInfo>,
    /// Headers in order, decoded, for the "all headers" view.
    pub headers: Vec<(String, String)>,
    /// Who vouches for the sender, spoofing hints, deceptive links, trackers.
    pub trust: Trust,
    /// Calendar invitations, cancellations and answers in the message (see `calendar.rs`).
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub invites: Vec<crate::calendar::Invite>,
    /// OpenPGP: encrypted, decrypted, signed (see `pgp/`).
    #[serde(skip_serializing_if = "Option::is_none")]
    pub pgp: Option<crate::pgp::PgpInfo>,
}

/// Trust signals of a message, computed by the engine (`trust.rs`).
#[derive(Debug, Clone, Serialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct Trust {
    /// SPF/DKIM/DMARC as checked by the receiving server; `None` when the
    /// message carries no Authentication-Results that can be trusted.
    pub auth: Option<AuthSummary>,
    /// Reasons to doubt the sender, most serious first.
    pub warnings: Vec<TrustWarning>,
    /// Replies would go to this domain, not the sender's.
    pub reply_to_domain: Option<String>,
    /// Links whose text shows another site than the one they open (marked
    /// with `data-lm-link-host` in the HTML).
    pub link_mismatches: u32,
    /// Tracking pixels and images from known trackers; always blocked.
    pub trackers: u32,
    /// Remote images that were not loaded (trackers included).
    pub blocked_images: u32,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AuthSummary {
    /// The authserv-id of the trusted header (the receiving server); empty
    /// when the server writes none (Microsoft 365).
    pub server: String,
    pub verdict: AuthVerdict,
    pub spf: Option<AuthCheck>,
    pub dkim: Option<AuthCheck>,
    pub dmarc: Option<AuthCheck>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub enum AuthVerdict {
    /// DMARC passed, or SPF/DKIM passed for the From domain with nothing
    /// failing; and no warning about the From address.
    Pass,
    /// DMARC failed, or SPF and DKIM both failed.
    Fail,
    /// Anything in between (no policy, a pass for another domain, neutral
    /// or temporary results, a sender warning).
    Partial,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct AuthCheck {
    pub result: AuthResult,
    /// Properties as reported (`smtp.mailfrom=example.com`,
    /// `header.d=example.com`, `reason=...`), for the details view.
    pub details: Vec<String>,
}

/// RFC 8601 result values (`hardfail` is read as `fail`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub enum AuthResult {
    Pass,
    Fail,
    Softfail,
    Neutral,
    None,
    Temperror,
    Permerror,
    Policy,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(tag = "kind", rename_all = "camelCase")]
pub enum TrustWarning {
    /// DMARC failed, or neither SPF nor DKIM vouches for the sender.
    NotAuthenticated,
    /// The display name shows an e-mail address other than the sender's.
    DisplayNameAddress { shown: String, actual: String },
    /// The sender's domain imitates a domain the user knows.
    Lookalike { domain: String, imitates: String },
}

/// How the engine unsubscribes from a mailing list.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum UnsubscribeMethod {
    /// RFC 8058: the engine sends an HTTPS POST; nothing is opened.
    OneClick,
    /// The engine sends an e-mail to the list's address.
    Mail,
    /// The sender's page, opened in the browser.
    Browser,
}

impl UnsubscribeMethod {
    pub fn as_str(self) -> &'static str {
        match self {
            UnsubscribeMethod::OneClick => "oneClick",
            UnsubscribeMethod::Mail => "mail",
            UnsubscribeMethod::Browser => "browser",
        }
    }
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct UnsubscribeInfo {
    pub method: UnsubscribeMethod,
    /// The host the request goes to, or the address the e-mail goes to.
    pub target: String,
    /// The page to open, for `Browser`.
    pub url: Option<String>,
    /// The subject of the e-mail, for `Mail`. The message chose it, so the
    /// interface shows it before anything is sent.
    pub subject: Option<String>,
    /// The body of the e-mail, for `Mail` (may be empty).
    pub body: Option<String>,
    /// The other ways the message offers, best first, for when the chosen
    /// one fails (a refused or failed one-click, a failed e-mail).
    pub alternatives: Vec<UnsubscribeOption>,
    /// The list: `list:<List-Id>`, else `from:<sender's address>`.
    pub list: String,
    /// When the user unsubscribed from this list, in milliseconds since the epoch.
    pub unsubscribed_at: Option<i64>,
}

/// One way to unsubscribe, with what the interface shows before using it.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct UnsubscribeOption {
    pub method: UnsubscribeMethod,
    /// The host the request goes to, or the address the e-mail goes to.
    pub target: String,
    /// The page to open, for `Browser`.
    pub url: Option<String>,
    /// The subject and body of the e-mail, for `Mail`.
    pub subject: Option<String>,
    pub body: Option<String>,
}

/// What `messages.unsubscribe` did.
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct UnsubscribeResult {
    pub method: UnsubscribeMethod,
    pub target: String,
    /// The page the interface opens, for `Browser`.
    pub url: Option<String>,
    /// Set when the engine unsubscribed (one-click or e-mail).
    pub unsubscribed_at: Option<i64>,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct MessageRef {
    pub folder: String,
    pub uid: u32,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(tag = "source", rename_all = "camelCase")]
pub enum AttachmentSource {
    /// A file uploaded during this session.
    Upload { id: String },
    /// A part of a message on the server (forwarding, reopening a draft).
    Part { folder: String, uid: u32, part: String },
    /// A whole message attached as `message/rfc822`.
    Message { folder: String, uid: u32 },
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DraftAttachment {
    #[serde(flatten)]
    pub source: AttachmentSource,
    pub filename: String,
    pub content_type: String,
    #[serde(default)]
    pub size: u64,
    /// Inline image referenced from the HTML as `cid:<content_id>`.
    #[serde(default)]
    pub inline: bool,
    #[serde(default)]
    pub content_id: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub enum ComposeMode {
    #[default]
    New,
    Reply,
    ReplyAll,
    Forward,
    ForwardAttachment,
    /// Reopen a sent or received message as a new one.
    EditAsNew,
    /// Continue a draft saved on the server.
    Draft,
}

/// A message being written. Saved as a draft or sent.
#[derive(Debug, Clone, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct Draft {
    #[serde(default)]
    pub mode: ComposeMode,
    #[serde(default)]
    pub identity_id: Option<String>,
    pub from: Option<Address>,
    #[serde(default)]
    pub to: Vec<Address>,
    #[serde(default)]
    pub cc: Vec<Address>,
    #[serde(default)]
    pub bcc: Vec<Address>,
    #[serde(default)]
    pub reply_to: Vec<Address>,
    #[serde(default)]
    pub subject: String,
    /// HTML body; `None` sends plain text only.
    #[serde(default)]
    pub html: Option<String>,
    /// Plain-text body. Derived from `html` when it is empty and HTML is set.
    #[serde(default)]
    pub text: String,
    #[serde(default)]
    pub attachments: Vec<DraftAttachment>,
    /// The message this one answers or forwards.
    #[serde(default)]
    pub source: Option<MessageRef>,
    #[serde(default)]
    pub in_reply_to: Option<String>,
    #[serde(default)]
    pub references: Vec<String>,
    #[serde(default)]
    pub priority: Priority,
    #[serde(default)]
    pub request_receipt: bool,
    /// The saved draft this replaces, removed after saving or sending.
    #[serde(default)]
    pub draft_ref: Option<MessageRef>,
    /// Message-ID, kept across saves of the same draft.
    #[serde(default)]
    pub message_id: Option<String>,
    /// "Remind me if nobody replies" (followup.rs), recorded once sent.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub follow_up: Option<crate::followup::FollowUpAsk>,
    /// Sign and/or encrypt with OpenPGP (`pgp/`).
    #[serde(default)]
    pub pgp: crate::pgp::DraftPgp,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Identity {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub name: String,
    pub email: String,
    #[serde(default)]
    pub reply_to: Option<String>,
    #[serde(default)]
    pub bcc: Option<String>,
    /// HTML signature.
    #[serde(default)]
    pub signature: String,
    #[serde(default)]
    pub is_default: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct Contact {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub emails: Vec<String>,
    #[serde(default)]
    pub phones: Vec<String>,
    #[serde(default)]
    pub organization: String,
    #[serde(default)]
    pub job_title: String,
    #[serde(default)]
    pub notes: String,
    #[serde(default)]
    pub birthday: Option<String>,
    #[serde(default)]
    pub groups: Vec<String>,
    /// Added automatically from sent messages, not by the user.
    #[serde(default)]
    pub collected: bool,
    #[serde(default)]
    pub updated_at: i64,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Quota {
    /// Bytes.
    pub used: u64,
    pub limit: u64,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Upload {
    pub id: String,
    pub filename: String,
    pub content_type: String,
    pub size: u64,
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct SendResult {
    pub message_id: String,
    /// A copy was saved in Sent.
    pub saved: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub warnings: Vec<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub enum OutboxStatus {
    /// Held until `send_at`; it can still be taken back.
    Waiting,
    /// On its way to the SMTP server.
    Sending,
    /// Sending failed; the message waits to be reopened.
    Failed,
}

/// A message in the outbox (see `outbox.rs`).
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct OutboxItem {
    pub id: String,
    /// When it goes out, in milliseconds since the epoch.
    pub send_at: i64,
    /// Milliseconds left until `send_at` when this was written, so a page
    /// whose clock differs from the engine's can still count down.
    pub wait_ms: u64,
    pub status: OutboxStatus,
    pub subject: String,
    /// Every recipient (To, Cc and Bcc).
    pub recipients: Vec<Address>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<crate::error::Error>,
    /// After a failure: a copy was saved in Drafts.
    pub saved_in_drafts: bool,
}

/// Something the UI should react to without asking.
#[derive(Debug, Clone, Serialize)]
#[serde(tag = "type", rename_all = "camelCase")]
pub enum MailEvent {
    /// Messages arrived in a folder; `latest` are the newest unread ones.
    NewMail { folder: String, unread: u32, latest: Vec<MessageSummary> },
    /// Something changed in a folder (flags, removals, other clients).
    FolderChanged { folder: String },
    /// Counters of several folders changed.
    Counts { folders: Vec<FolderCount> },
    /// The connection to the server was lost or came back.
    Connection { online: bool },
    /// A message held in the outbox was sent.
    OutboxSent { id: String, subject: String, result: SendResult },
    /// A message held in the outbox could not be sent. It stays there
    /// (`messages.cancelSend` hands it back) and, when `saved_in_drafts`, a
    /// copy waits in Drafts too.
    #[serde(rename_all = "camelCase")]
    OutboxFailed { id: String, subject: String, error: crate::error::Error, saved_in_drafts: bool },
    /// The scheduled messages changed (added, sent, cancelled, failed).
    ScheduledChanged,
    /// A scheduled message was sent.
    ScheduledSent { id: String, subject: String, result: SendResult },
    /// A scheduled message could not be sent; it stays in the list, failed.
    ScheduledFailed { id: String, subject: String, error: crate::error::Error },
    /// Snoozed messages came back to `folder`.
    SnoozeWoke { folder: String, count: u32 },
    /// The follow-up reminders changed (added, due, dropped, done).
    FollowUpsChanged,
    /// A follow-up reminder is due: its message is in the Follow up list.
    FollowUpDue { id: String, kind: crate::followup::FollowUpKind, subject: String, folder: String, uid: u32 },
    /// A calendar and contacts sync or write finished; `contacts` and
    /// `calendar` tell what changed.
    DavChanged { contacts: bool, calendar: bool },
}

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct FolderCount {
    pub path: String,
    pub total: u32,
    pub unread: u32,
}
