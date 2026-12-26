/**
 * The bridge to the mail engine. The native app calls it through its backend
 * (host.ts); the browser through the web server's HTTP API. Both run the
 * same methods, so the UI never needs to know which.
 */
import * as host from "./host";
import type { AccountConfig, AccountInfo, DesktopSettings, MailEvent, Upload } from "./types";

export { isDesktop, isMobile } from "./host";

const { isDesktop } = host;

export type ErrorKind =
	| "auth"
	| "network"
	| "tls"
	| "notFound"
	| "invalid"
	| "server"
	| "unsupported"
	| "tooLarge"
	| "sessionExpired"
	| "internal";

export class ApiError extends Error {
	kind: ErrorKind;
	detail?: string;
	/** A more specific cause, for its own text (e.g. `oauthRevoked`). */
	code?: string;

	constructor(kind: ErrorKind, message: string, detail?: string, code?: string) {
		super(message);
		this.kind = kind;
		this.detail = detail;
		this.code = code;
	}
}

function toApiError(e: unknown): ApiError {
	if (e instanceof ApiError) return e;
	if (e && typeof e === "object" && "kind" in e && "message" in e) {
		const o = e as { kind: ErrorKind; message: string; detail?: string; code?: string };
		return new ApiError(o.kind, o.message, o.detail, o.code);
	}
	return new ApiError("internal", typeof e === "string" ? e : e instanceof Error ? e.message : "Unexpected error.");
}

/** The desktop account the calls are for; the web session has just one. */
let accountId: string | null = null;
let onSessionExpired: (() => void) | null = null;

export function setAccount(id: string | null) {
	accountId = id;
}

export function currentAccountId() {
	return accountId;
}

export function setSessionExpiredHandler(handler: () => void) {
	onSessionExpired = handler;
}

async function http<T>(path: string, init: RequestInit = {}): Promise<T> {
	let response: Response;
	try {
		response = await fetch(path, {
			credentials: "same-origin",
			...init,
			headers: { "x-lowmail": "1", ...(init.headers ?? {}) },
		});
	} catch (e) {
		throw new ApiError("network", "The LowMail server cannot be reached.", String(e));
	}
	const text = await response.text();
	let body: unknown = null;
	try {
		body = text ? JSON.parse(text) : null;
	} catch {
		body = null;
	}
	if (!response.ok) {
		const err = body && typeof body === "object" ? toApiError(body) : new ApiError("internal", `HTTP ${response.status}`);
		if (err.kind === "sessionExpired") onSessionExpired?.();
		throw err;
	}
	return body as T;
}

/** Calls an engine method (see internal/service). */
export async function call<T = unknown>(method: string, params: Record<string, unknown> = {}): Promise<T> {
	return callAs<T>(accountId, method, params);
}

/** Calls an engine method for a given desktop account, open or not (the
 * web session has just one, so `account` is ignored there). */
export async function callAs<T = unknown>(account: string | null, method: string, params: Record<string, unknown> = {}): Promise<T> {
	if (isDesktop) return desktop.invoke<T>("rpc", { accountId: account, method, params });
	return http<T>(`api/rpc/${method}`, {
		method: "POST",
		headers: { "content-type": "application/json" },
		body: JSON.stringify(params),
	});
}

// ---- web session ----

export interface WebConfig {
	productName: string;
	domain: string | null;
	version: string;
	filters: boolean;
	/** Web Push is on for this server (`LOWMAIL_PUSH`). */
	push?: boolean;
	/** Sign-in providers the administrator turned on (`LOWMAIL_OAUTH`). */
	oauth?: OAuthProvider[];
}

// oauth
export interface OAuthProvider {
	id: string;
	name: string;
}

export type OAuthKind = "google" | "microsoft" | "generic";

/** A finished sign-in with a provider (desktop), kept by the app until the
 * account is saved; it carries no token. */
export interface OAuthSignIn {
	grant: string;
	email: string;
	name: string | null;
	provider: OAuthKind;
	providerName: string;
	account: AccountConfig | null;
}

export interface OAuthSignInRequest {
	provider: string;
	/** Signing in again for this saved account. */
	account?: string;
	email?: string;
	issuer?: string;
	clientId?: string;
	scopes?: string;
	doneText?: string;
	failedText?: string;
}

export interface AccountOAuth {
	provider: OAuthKind;
	name: string;
	signedIn: boolean;
}

const postJson = <T>(path: string, body: unknown) =>
	http<T>(path, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) });

export const web = {
	config: () => http<WebConfig>("api/config"),
	session: () => http<{ account: AccountInfo }>("api/session"),
	login: (email: string, password: string) =>
		http<{ account: AccountInfo }>("api/login", {
			method: "POST",
			headers: { "content-type": "application/json" },
			body: JSON.stringify({ email, password }),
		}),
	logout: () => http<unknown>("api/logout", { method: "POST" }),
	/** Where the browser goes to sign in with a provider (a full page load). */
	oauthStart: (provider: string, hint?: string) =>
		`api/oauth/start?provider=${encodeURIComponent(provider)}${hint ? `&hint=${encodeURIComponent(hint)}` : ""}`,
	// Web Push
	pushKey: () => http<{ publicKey: string }>("api/push/key"),
	pushStatus: (endpoint: string) => postJson<{ subscribed: boolean; publicKey: string }>("api/push/status", { endpoint }),
	pushSubscribe: (subscription: PushSubscriptionJSON, strings: { one: string; many: string; noSubject: string; followUp?: string }) =>
		postJson<unknown>("api/push/subscribe", { ...subscription, strings }),
	pushUnsubscribe: (endpoint: string) => postJson<unknown>("api/push/unsubscribe", { endpoint }),
};

// ---- desktop accounts ----

export const desktop = {
	async invoke<T>(command: string, args: Record<string, unknown> = {}): Promise<T> {
		try {
			return await host.invoke<T>(command, args);
		} catch (e) {
			throw toApiError(e);
		}
	},
	accounts: () => desktop.invoke<AccountConfig[]>("accounts_list"),
	saveAccount: (account: AccountConfig, password: string | null, oauthGrant: string | null = null) =>
		desktop.invoke<AccountConfig>("account_save", { account, password, oauthGrant }),
	deleteAccount: (id: string) => desktop.invoke<void>("account_delete", { id }),
	testAccount: (account: AccountConfig, password: string | null, oauthGrant: string | null = null) =>
		desktop.invoke<void>("account_test", { account, password, oauthGrant }),
	discover: (email: string) => desktop.invoke<AccountConfig>("account_discover", { email }),
	connect: (id: string, password: string | null = null, oauthGrant: string | null = null) =>
		desktop.invoke<AccountInfo>("account_connect", { id, password, oauthGrant }),
	hasPassword: (id: string) => desktop.invoke<boolean>("account_has_password", { id }),
	// oauth: sign in with a provider in the system browser.
	oauthProviders: (email: string | null) =>
		desktop.invoke<{ available: OAuthProvider[]; suggested: OAuthKind | null }>("oauth_providers", { email }),
	oauthSignIn: (request: OAuthSignInRequest) => desktop.invoke<OAuthSignIn>("oauth_sign_in", { request }),
	oauthCancel: () => desktop.invoke<void>("oauth_cancel"),
	accountOAuth: (id: string) => desktop.invoke<AccountOAuth | null>("account_oauth", { id }),
	// Tray and start with the system (desktop only, not Android).
	settings: () => desktop.invoke<DesktopSettings>("desktop_settings"),
	setCloseToTray: (on: boolean) => desktop.invoke<void>("set_close_to_tray", { on }),
	setAutostart: (on: boolean) => desktop.invoke<void>("set_autostart", { on }),
	setTrayLanguage: (language: string) => desktop.invoke<void>("set_tray_language", { language }),
	// unified-followup: unread mail of every account in the tray, and
	// watching an account that is not on screen.
	setTrayUnread: (count: number, text: string) => desktop.invoke<void>("set_tray_unread", { count, text }),
	watch: (accountId: string) => desktop.invoke<void>("watch", { accountId }),
};

// ---- files ----

/** The largest file that can be attached, as in the engine. */
const MAX_UPLOAD = 50 * 1024 * 1024;
/** Larger files go to the backend in pieces of this size: one call carries at
 * most 64 MB, and only between calls is it known how far it got. */
const UPLOAD_PIECE = 4 * 1024 * 1024;

/** The contents of a file in base64: raw request bodies do not reach the
 * backend on Android. */
function base64(data: Blob, name: string): Promise<string> {
	return new Promise((resolve, reject) => {
		const reader = new FileReader();
		reader.onload = () => resolve(String(reader.result).split(",", 2)[1] ?? "");
		reader.onerror = () => reject(new ApiError("invalid", `${name} could not be read.`, String(reader.error)));
		reader.readAsDataURL(data);
	});
}

async function handOver(file: File, account: string | null, sent: (bytes: number) => void): Promise<Upload> {
	if (file.size > MAX_UPLOAD) throw new ApiError("tooLarge", "Files can have at most 50 MB.");
	const about = { accountId: account ?? accountId, filename: file.name, contentType: file.type };
	if (file.size <= UPLOAD_PIECE) return desktop.invoke<Upload>("upload", { ...about, data: await base64(file, file.name) });
	const transfer = crypto.randomUUID();
	for (let start = 0; ; ) {
		const end = Math.min(start + UPLOAD_PIECE, file.size);
		const more = end < file.size;
		const done = await desktop.invoke<Upload | null>("upload", { ...about, transfer, more, data: await base64(file.slice(start, end), file.name) });
		sent(end);
		if (!more) return done as Upload;
		start = end;
	}
}

/** Uploads files for a message being written (desktop: for `account`, else
 * the open one). `sent` hears how much of a large file got there (desktop). */
export async function upload(files: File[], account: string | null = null, sent?: (index: number, bytes: number) => void): Promise<Upload[]> {
	if (isDesktop) {
		const out: Upload[] = [];
		for (const [i, file] of files.entries()) out.push(await handOver(file, account, (bytes) => sent?.(i, bytes)));
		return out;
	}
	const form = new FormData();
	for (const f of files) form.append("file", f, f.name);
	const res = await http<{ uploads: Upload[] }>("api/upload", { method: "POST", body: form });
	return res.uploads;
}

/** Attachment chosen from disk with the native dialog (desktop only). */
export async function uploadFromDisk(account: string | null = null): Promise<Upload[]> {
	return desktop.invoke<Upload[]>("upload_pick", { accountId: account ?? accountId });
}

function query(params: Record<string, string | number>) {
	return new URLSearchParams(Object.entries(params).map(([k, v]) => [k, String(v)])).toString();
}

export function attachmentUrl(folder: string, uid: number, part: string, inline = false) {
	return `api/download/attachment?${query({ folder, uid, part, inline: inline ? 1 : 0 })}`;
}

function clickDownload(url: string) {
	const a = document.createElement("a");
	a.href = url;
	a.rel = "noopener";
	a.download = "";
	document.body.appendChild(a);
	a.click();
	a.remove();
}

// The desktop calls below take the message's `account` (the lists of every
// account); without one, the open account.

export async function saveAttachment(folder: string, uid: number, part: string, account?: string) {
	if (isDesktop) return desktop.invoke<boolean>("attachment_save", { accountId: account ?? accountId, folder, uid, part });
	clickDownload(attachmentUrl(folder, uid, part));
	return true;
}

/** Opens an attachment with the system's app (desktop) or in a new tab. */
export async function openAttachment(folder: string, uid: number, part: string, account?: string) {
	if (isDesktop) return desktop.invoke<void>("attachment_open", { accountId: account ?? accountId, folder, uid, part });
	window.open(attachmentUrl(folder, uid, part, true), "_blank", "noopener");
}

export async function saveMessage(folder: string, uid: number, account?: string) {
	if (isDesktop) return desktop.invoke<boolean>("message_save", { accountId: account ?? accountId, folder, uid });
	clickDownload(`api/download/message?${query({ folder, uid })}`);
	return true;
}

/** Saves text as a file (contacts export, for example). */
export async function saveText(filename: string, text: string, type = "text/plain") {
	if (isDesktop) return desktop.invoke<boolean>("text_save", { filename, text });
	const url = URL.createObjectURL(new Blob([text], { type }));
	const a = document.createElement("a");
	a.href = url;
	a.download = filename;
	a.click();
	setTimeout(() => URL.revokeObjectURL(url), 10_000);
	return true;
}

/** Hands an address to the system's default app (native app) or opens it in
 * a new tab. Rejects when that fails: call `openLink` (open-link.ts), which
 * tells the user. */
export async function openExternal(url: string): Promise<void> {
	if (isDesktop) return desktop.invoke<void>("open_external", { url });
	if (/^https?:/i.test(url)) {
		window.open(url, "_blank", "noopener,noreferrer");
		return;
	}
	// Phone numbers go to an app: a new tab for them would stay empty.
	const a = document.createElement("a");
	a.href = url;
	a.click();
}

// ---- events ----

/** Listens to new mail and changes. Returns a function that stops listening. */
export async function listen(onEvent: (event: MailEvent) => void, onError?: () => void): Promise<() => void> {
	if (isDesktop) {
		const id = accountId;
		await desktop.invoke("watch", { accountId: id });
		return host.listen<{ accountId: string; event: MailEvent }>("mail-event", (e) => {
			if (e.accountId === id) onEvent(e.event);
		});
	}
	return openEventSource(onEvent, onError);
}

/** Desktop: the events of every account watched since the app started,
 * with the account they belong to (the web session has just one account, so
 * this listens to nothing there). */
export async function listenAllAccounts(onEvent: (accountId: string, event: MailEvent) => void): Promise<() => void> {
	if (!isDesktop) return () => {};
	return host.listen<{ accountId: string; event: MailEvent }>("mail-event", (e) => onEvent(e.accountId, e.event));
}

function openEventSource(onEvent: (event: MailEvent) => void, onError?: () => void): () => void {
	let source: EventSource | null = null;
	let stopped = false;
	let retry: ReturnType<typeof setTimeout> | undefined;
	const open = () => {
		source = new EventSource("api/events");
		source.onmessage = (m) => {
			try {
				onEvent(JSON.parse(m.data));
			} catch {
				// Comments and malformed events are ignored.
			}
		};
		source.onerror = () => {
			source?.close();
			onError?.();
			if (!stopped) retry = setTimeout(open, 10_000);
		};
	};
	open();
	return () => {
		stopped = true;
		clearTimeout(retry);
		source?.close();
	};
}
