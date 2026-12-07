/** Types shared with the Rust engine (crates/lowmail-core/src/model.rs). */

export type Security = "tls" | "startTls" | "none";

export interface Endpoint {
	host: string;
	port: number;
	security: Security;
	acceptInvalidCerts: boolean;
}

export interface AccountConfig {
	id: string;
	label: string;
	name: string;
	email: string;
	username: string;
	imap: Endpoint;
	smtp: Endpoint;
	sieve: Endpoint | null;
	smtpAuth: boolean;
}

export interface AccountInfo {
	id: string;
	email: string;
	name: string;
	capabilities: string[];
	filters: boolean;
}

export type FolderRole = "inbox" | "sent" | "drafts" | "trash" | "junk" | "archive" | "snoozed";

export interface Folder {
	path: string;
	name: string;
	displayPath: string;
	parent: string | null;
	delimiter: string | null;
	depth: number;
	role: FolderRole | null;
	subscribed: boolean;
	selectable: boolean;
	canHaveChildren: boolean;
	total: number;
	unread: number;
}

export interface Address {
	name?: string | null;
	email: string;
}

export interface Flags {
	seen: boolean;
	flagged: boolean;
	answered: boolean;
	forwarded: boolean;
	draft: boolean;
	deleted: boolean;
	junk: boolean;
	keywords?: string[];
}

export type Priority = "high" | "normal" | "low";

export interface MessageSummary {
	uid: number;
	folder: string;
	messageId: string | null;
	subject: string;
	from: Address[];
	to: Address[];
	cc: Address[];
	date: number;
	size: number;
	flags: Flags;
	hasAttachments: boolean;
	priority: Priority;
	inReplyTo: string | null;
	references?: string[];
	listUnsubscribe: boolean;
	/** Snoozed by LowMail until `until`, or `back` from snooze (timers.rs). */
	snooze?: SnoozeMark;
	/** Desktop, in the lists of every account: the account the message
	 * belongs to (set by the interface, not the engine). */
	account?: string;
}

export interface SnoozeMark {
	/** Milliseconds since the epoch. */
	until: number;
	back: boolean;
}

export type SortField = "date" | "arrival" | "from" | "to" | "subject" | "size";

export interface Sort {
	field: SortField;
	descending: boolean;
}

export type SearchScope = "headers" | "from" | "to" | "subject" | "body" | "everything";

export interface Filter {
	text: string;
	scope: SearchScope;
	unread: boolean;
	flagged: boolean;
	answered: boolean;
	unanswered: boolean;
	since: string | null;
	before: string | null;
	larger: number | null;
	/** Search operators of the search box, parsed by `search-query.ts`. */
	query?: Query | null;
}

/** A search expression (model.rs `Query`). Dates are `YYYY-MM-DD`; `before`
 * is exclusive, `after` inclusive; sizes in bytes. */
export type Query =
	| { kind: "and"; terms: Query[] }
	| { kind: "or"; terms: Query[] }
	| { kind: "not"; term: Query }
	| { kind: "text" | "from" | "to" | "cc" | "subject" | "body" | "keyword"; value: string }
	| { kind: "hasAttachment" | "unread" | "read" | "flagged" | "unflagged" | "answered" | "unanswered" }
	| { kind: "before" | "after" | "on"; date: string }
	| { kind: "larger" | "smaller"; bytes: number };

/** A named search shown under the folders (model.rs `SavedSearch`). */
export interface SavedSearch {
	id: string;
	name: string;
	query: string;
	scope: SearchScope;
}

export interface MessagePage {
	folder: string;
	uidValidity: number;
	total: number;
	offset: number;
	items: MessageSummary[];
	uids: number[];
	/** Listed with `group`: the UIDs of each conversation, in list order. */
	threads?: number[][];
	/** From the local copy of the mail, shown while the server answers. */
	cached?: boolean;
	/** The server could not be reached: the saved mail. */
	offline?: boolean;
}

/** `messages.searchAll` with `group`: conversations as indexes into `items`. */
export interface GroupedResults {
	items: MessageSummary[];
	threads: number[][];
}

export interface AttachmentInfo {
	part: string;
	filename: string;
	contentType: string;
	size: number;
	inline: boolean;
	contentId?: string;
}

export interface Message extends MessageSummary {
	replyTo: Address[];
	bcc: Address[];
	html: string | null;
	text: string | null;
	remoteContent: boolean;
	attachments: AttachmentInfo[];
	receiptTo: Address | null;
	unsubscribe: string | null;
	unsubscribePost: boolean;
	unsubscribeInfo: UnsubscribeInfo | null;
	headers: [string, string][];
	trust: Trust;
	/** Calendar invitations found in the message (calendar.rs). */
	invites?: Invite[];
	/** OpenPGP: encrypted and/or signed (pgp/). */
	pgp?: PgpInfo;
}

export type AuthResult = "pass" | "fail" | "softfail" | "neutral" | "none" | "temperror" | "permerror" | "policy";

export interface AuthCheck {
	result: AuthResult;
	/** `smtp.mailfrom=example.com`, `header.d=example.com`, `reason=...` */
	details: string[];
}

export interface AuthSummary {
	/** authserv-id of the receiving server that checked the message; empty when it writes none. */
	server: string;
	verdict: "pass" | "fail" | "partial";
	spf: AuthCheck | null;
	dkim: AuthCheck | null;
	dmarc: AuthCheck | null;
}

export type TrustWarning =
	| { kind: "notAuthenticated" }
	| { kind: "displayNameAddress"; shown: string; actual: string }
	| { kind: "lookalike"; domain: string; imitates: string };

/** Trust signals computed by the engine for the reading pane. */
export interface Trust {
	auth: AuthSummary | null;
	warnings: TrustWarning[];
	replyToDomain: string | null;
	linkMismatches: number;
	trackers: number;
	blockedImages: number;
}

/** How the engine leaves a mailing list: one-click POST, an e-mail, or the sender's page. */
export type UnsubscribeMethod = "oneClick" | "mail" | "browser";

export interface UnsubscribeInfo {
	method: UnsubscribeMethod;
	/** Host the request goes to, or the address the e-mail goes to. */
	target: string;
	/** Page to open, for "browser". */
	url: string | null;
	/** Subject and body of the e-mail, for "mail": chosen by the message, so shown before sending. */
	subject: string | null;
	body: string | null;
	/** The other ways the message offers, best first, for when the chosen one fails. */
	alternatives: UnsubscribeOption[];
	/** `list:<List-Id>` or `from:<sender address>`. */
	list: string;
	unsubscribedAt: number | null;
}

/** One way to unsubscribe, with what the dialog shows before using it. */
export interface UnsubscribeOption {
	method: UnsubscribeMethod;
	target: string;
	url: string | null;
	subject: string | null;
	body: string | null;
}

export interface UnsubscribeResult {
	method: UnsubscribeMethod;
	target: string;
	url: string | null;
	unsubscribedAt: number | null;
}

export interface MessageRef {
	folder: string;
	uid: number;
	/** Desktop: the message's account when it is not the open one (the lists
	 * of every account); never sent to the engine. */
	account?: string;
}

export type AttachmentSource =
	| { source: "upload"; id: string }
	| { source: "part"; folder: string; uid: number; part: string }
	| { source: "message"; folder: string; uid: number };

export type DraftAttachment = AttachmentSource & {
	filename: string;
	contentType: string;
	size: number;
	inline?: boolean;
	contentId?: string | null;
};

export type ComposeMode = "new" | "reply" | "replyAll" | "forward" | "forwardAttachment" | "editAsNew" | "draft";

export interface Draft {
	mode: ComposeMode;
	identityId: string | null;
	from: Address | null;
	to: Address[];
	cc: Address[];
	bcc: Address[];
	replyTo: Address[];
	subject: string;
	html: string | null;
	text: string;
	attachments: DraftAttachment[];
	source: MessageRef | null;
	inReplyTo: string | null;
	references: string[];
	priority: Priority;
	requestReceipt: boolean;
	draftRef: MessageRef | null;
	messageId: string | null;
	/** "Remind me if nobody replies" (followup.rs). */
	followUp?: FollowUpAsk | null;
	/** Sign and/or encrypt with OpenPGP (pgp/). */
	pgp?: DraftPgp;
}

export interface Identity {
	id: string;
	name: string;
	email: string;
	replyTo: string | null;
	bcc: string | null;
	signature: string;
	isDefault: boolean;
}

export interface Contact {
	id: string;
	name: string;
	emails: string[];
	phones: string[];
	organization: string;
	jobTitle: string;
	notes: string;
	birthday: string | null;
	groups: string[];
	collected: boolean;
	updatedAt: number;
}

export interface Quota {
	used: number;
	limit: number;
}

export interface Upload {
	id: string;
	filename: string;
	contentType: string;
	size: number;
}

export interface FolderCount {
	path: string;
	total: number;
	unread: number;
}

export type MailEvent =
	| { type: "newMail"; folder: string; unread: number; latest: MessageSummary[] }
	| { type: "folderChanged"; folder: string }
	| { type: "counts"; folders: FolderCount[] }
	| { type: "connection"; online: boolean }
	| { type: "outboxSent"; id: string; subject: string; result: SendResult }
	| { type: "outboxFailed"; id: string; subject: string; error: { kind: string; message: string; detail?: string }; savedInDrafts: boolean }
	| { type: "scheduledChanged" }
	| { type: "scheduledSent"; id: string; subject: string; result: SendResult }
	| { type: "scheduledFailed"; id: string; subject: string; error: { kind: string; message: string; detail?: string } }
	| { type: "snoozeWoke"; folder: string; count: number }
	| { type: "followUpsChanged" }
	| { type: "followUpDue"; id: string; kind: FollowUpKind; subject: string; folder: string; uid: number }
	// dav: a calendar and contacts sync or write finished
	| { type: "davChanged"; contacts: boolean; calendar: boolean };

/** unified-followup: "remind me if nobody replies" in the editor: at a time,
 * or this long after the message goes out (followup.rs `FollowUpAsk`). */
export interface FollowUpAsk {
	at?: number;
	afterMs?: number;
}

export type FollowUpKind = "noReply" | "remind";

/** A follow-up reminder (followup.rs `FollowUpItem`). */
export interface FollowUpItem {
	id: string;
	kind: FollowUpKind;
	/** Milliseconds since the epoch. */
	dueAt: number;
	/** In the Follow up list now (otherwise waiting for its time). */
	due: boolean;
	subject: string;
	/** Recipients of a sent message, the sender of another. */
	people: Address[];
	folder: string;
	uid: number;
	messageId: string | null;
	sentAt: number;
}

/** Label colours (model.rs `LABEL_COLORS`), shown with `--lm-label-*`. */
export const LABEL_COLORS = ["slate", "crimson", "amber", "emerald", "cyan", "ocean", "violet", "rose"] as const;
export type LabelColor = (typeof LABEL_COLORS)[number];

/** A label: an IMAP keyword with a name and a colour (model.rs `Label`). */
export interface Label {
	id: string;
	name: string;
	keyword: string;
	color: LabelColor;
}

export interface LabelState {
	labels: Label[];
	/** The server keeps new keywords (`\*` in PERMANENTFLAGS). */
	canCreate: boolean;
}

/** A message scheduled for a date and time (scheduled.rs). */
export interface ScheduledItem {
	id: string;
	/** Milliseconds since the epoch. */
	sendAt: number;
	status: OutboxStatus;
	subject: string;
	recipients: Address[];
	files: number;
	error?: { kind: string; message: string; detail?: string };
}

export interface SendResult {
	messageId: string;
	saved: boolean;
	warnings?: string[];
}

export type OutboxStatus = "waiting" | "sending" | "failed";

/** A message held before sending ("undo send"; outbox.rs). */
export interface OutboxItem {
	id: string;
	/** Milliseconds since the epoch, by the engine's clock. */
	sendAt: number;
	/** Milliseconds left until `sendAt`, measured by the engine. */
	waitMs: number;
	status: OutboxStatus;
	subject: string;
	recipients: Address[];
	error?: { kind: string; message: string; detail?: string };
	savedInDrafts: boolean;
}

// ---- filters (sieve.rs) ----

export type FilterField = "from" | "to" | "cc" | "recipient" | "subject" | "body" | "header" | "size";
export type FilterOp = "contains" | "notContains" | "is" | "isNot" | "startsWith" | "endsWith" | "over" | "under";

export interface FilterCondition {
	field: FilterField;
	header: string;
	op: FilterOp;
	value: string;
}

export type FilterAction =
	| { type: "move"; folder: string }
	| { type: "copy"; folder: string }
	| { type: "markRead" }
	| { type: "flag" }
	| { type: "forward"; to: string; keep: boolean }
	| { type: "discard" }
	| { type: "reject"; message: string };

export interface FilterRule {
	id: string;
	name: string;
	enabled: boolean;
	matchAll: boolean;
	conditions: FilterCondition[];
	actions: FilterAction[];
	stop: boolean;
}

export interface Vacation {
	enabled: boolean;
	subject: string;
	body: string;
	days: number;
	start: string | null;
	end: string | null;
	addresses: string[];
}

export interface Filters {
	rules: FilterRule[];
	vacation: Vacation;
}

export interface FilterState {
	filters: Filters;
	foreignScript: string | null;
	foreignContent: string | null;
	extensions: string[];
}

/** Tray and start with the system: for the whole desktop app, not per account. */
export interface DesktopSettings {
	closeToTray: boolean;
	autostart: boolean;
}

/** Preferences, stored per account on the server or in the desktop database. */
export interface Settings {
	language: "auto" | "pt-BR" | "en";
	theme: "system" | "light" | "dark";
	layout: "columns" | "rows" | "list";
	density: "compact" | "comfortable";
	markReadDelay: number;
	showImages: "never" | "contacts" | "always";
	trustedSenders: string[];
	composeHtml: boolean;
	replyOnTop: boolean;
	saveSent: boolean;
	autosaveSeconds: number;
	/** Seconds a sent message is held so it can be undone; 0 sends at once. */
	undoSendSeconds: number;
	confirmPermanentDelete: boolean;
	readReceipts: "ask" | "always" | "never";
	notifications: boolean;
	/** Web Push notifications show sender and subject (else just "New message"); read by the server. */
	pushPreview: boolean;
	pageSize: number;
	sort: Sort;
	/** The message list shows one row per conversation. */
	groupConversations: boolean;
}

// ---- invites-screener (calendar.rs, screener.rs) ----

/** A start or end of an event. `local` is the wall-clock time in `tz`
 * (`YYYY-MM-DDTHH:MM:SS`), or the date for all-day events (`YYYY-MM-DD`). */
export interface EventTime {
	/** Milliseconds since the epoch; null for dates, floating times and zones the calendar does not describe. */
	utc: number | null;
	local: string;
	/** The TZID (`UTC` for times in UTC); null for dates and floating times. */
	tz: string | null;
	allDay: boolean;
}

export type InviteMethod = "request" | "cancel" | "reply" | "publish" | "other";
export type PartStat = "needsAction" | "accepted" | "declined" | "tentative" | "delegated" | "other";
export type AttendeeRole = "chair" | "required" | "optional" | "nonParticipant";

export interface Attendee {
	name?: string;
	email: string;
	status: PartStat;
	role: AttendeeRole;
	me: boolean;
}

export interface Recurrence {
	freq: string;
	interval: number;
	count: number | null;
	/** `YYYY-MM-DD` */
	until: string | null;
	/** `MO`, `1MO`, `-1FR`... */
	byDay: string[];
	byMonthDay: number[];
	byMonth: number[];
	rule: string;
}

export interface MyResponse {
	status: PartStat;
	at: number | null;
	/** False when the answer was to an earlier version of the event. */
	current: boolean;
}

export interface Invite {
	part: string;
	method: InviteMethod;
	uid: string;
	sequence: number;
	recurrenceId: EventTime | null;
	summary: string;
	location: string | null;
	description: string | null;
	start: EventTime | null;
	end: EventTime | null;
	status: string | null;
	organizer: Address | null;
	attendees: Attendee[];
	moreAttendees: number;
	recurrence: Recurrence | null;
	response: MyResponse | null;
	canRespond: boolean;
	/** dav: the event is in one of the user's calendars. */
	inCalendar: boolean;
}

export interface ScreenedSender {
	email: string;
	name?: string;
	at: number;
}

export interface ScreenerSettings {
	enabled: boolean;
	folder: string | null;
	allowed: ScreenedSender[];
	blocked: ScreenedSender[];
}

export interface SenderGroup {
	sender: Address;
	count: number;
	unread: number;
	latest: number;
	messages: MessageSummary[];
}

export interface ScreenerDecision {
	email: string;
	moved: { folder: string; uids: number[] } | null;
}

/** The local copy of the mail (`cache.status`). */
export interface CacheStatus {
	/** The app (or the web server's administrator) allows a copy. */
	available: boolean;
	enabled: boolean;
	maxMb: number;
	usedBytes: number;
	messages: number;
	bodies: number;
	bodyBytes: number;
	/** Web: wiped when the session ends. */
	wipedOnClose: boolean;
	/** The server could not be reached the last time it was asked. */
	offline: boolean;
}

// ---- OpenPGP (crates/lowmail-core/src/pgp) ----

export type PgpDecryption = "decrypted" | "locked" | "noKey" | "failed";
export type PgpSignatureState = "verified" | "mismatch" | "unknownKey" | "bad";

export interface PgpSignature {
	state: PgpSignatureState;
	/** The signing key's user id. */
	signer: string | null;
	fingerprint: string | null;
	keyId: string | null;
	/** Where the key came from: own, import, attachment, wkd, autocrypt. */
	source: string | null;
	created: number | null;
}

/** The OpenPGP state of a message in the reading pane. */
export interface PgpInfo {
	encrypted: boolean;
	inline: boolean;
	/** `null` when the message was not decrypted (not encrypted, or read for its headers). */
	decryption: PgpDecryption | null;
	/** The account's keys that can open it, when they are all locked. */
	keys: string[];
	signature: PgpSignature | null;
	error?: string;
}

export interface DraftPgp {
	sign: boolean;
	encrypt: boolean;
}

export interface PgpSettings {
	signAll: boolean;
	autocrypt: boolean;
	preferEncrypt: boolean;
	/** 0: until sign-out. */
	autoLockMinutes: number;
}

export interface PgpOwnKey {
	fingerprint: string;
	userId: string;
	emails: string[];
	created: number;
	expires: number | null;
	algorithm: string;
	canEncrypt: boolean;
	/** The address it is bound to. */
	email: string;
	unlocked: boolean;
}

export interface PgpStatus {
	keys: PgpOwnKey[];
	settings: PgpSettings;
}

export interface PgpPublicKey {
	email: string;
	fingerprint: string;
	userId: string;
	source: string;
	preferEncrypt: boolean;
	seenAt: number;
	canEncrypt: boolean;
}

/** Whether the recipients of a message can get it encrypted (`pgp.recipients`). */
export interface PgpReadiness {
	ownKey: boolean;
	unlocked: boolean;
	fingerprint: string | null;
	missing: string[];
	recommend: boolean;
	signDefault: boolean;
}
