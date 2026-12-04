/**
 * Small helpers of the webmail's service worker and Web Push support, kept
 * free of application state so they can be tested on their own.
 */

/** Bytes of a base64url string (VAPID keys come like this). */
export function base64UrlToBytes(value: string): Uint8Array<ArrayBuffer> {
	const b64 = value.replace(/-/g, "+").replace(/_/g, "/");
	const binary = atob(b64 + "=".repeat((4 - (b64.length % 4)) % 4));
	const out = new Uint8Array(binary.length);
	for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i);
	return out;
}

/** base64url (no padding) of bytes. */
export function bytesToBase64Url(bytes: ArrayBuffer | Uint8Array): string {
	const view = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
	let binary = "";
	for (const b of view) binary += String.fromCharCode(b);
	return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

/** Whether a subscription was made with this server key. */
export function sameKey(subscriptionKey: ArrayBuffer | null | undefined, serverKey: string): boolean {
	return !!subscriptionKey && bytesToBase64Url(subscriptionKey) === serverKey.replace(/=+$/, "");
}

/** A message a notification points at. */
export interface OpenTarget {
	account: string;
	folder: string;
	uid: number;
	/** unified-followup: the follow-up reminder that came due (its message
	 * is looked up again, it may have moved). */
	followUp?: string;
}

/** The message in a `#open?account=…&folder=…&uid=…` address (a notification
 * clicked with no tab open), or null. */
export function parseOpenHash(hash: string): OpenTarget | null {
	const h = hash.startsWith("#") ? hash.slice(1) : hash;
	if (!h.startsWith("open?")) return null;
	const q = new URLSearchParams(h.slice(5));
	return openTarget({ account: q.get("account"), folder: q.get("folder"), uid: q.get("uid"), followUp: q.get("followUp") });
}

/** A checked target from a service worker message or an address. */
export function openTarget(data: unknown): OpenTarget | null {
	if (!data || typeof data !== "object") return null;
	const d = data as { account?: unknown; folder?: unknown; uid?: unknown; followUp?: unknown };
	const account = typeof d.account === "string" ? d.account : "";
	if (typeof d.followUp === "string" && /^[\w-]{1,64}$/.test(d.followUp)) return { account, folder: "", uid: 0, followUp: d.followUp };
	const uid = Number(d.uid);
	if (typeof d.folder !== "string" || !d.folder || !Number.isInteger(uid) || uid <= 0) return null;
	return { account, folder: d.folder, uid };
}

/** Why notifications with the tab closed cannot be turned on here, if not. */
export type PushBlocker = "desktop" | "server" | "insecure" | "browser" | null;

export function pushBlocker(env: { desktop: boolean; serverPush: boolean; secure: boolean; serviceWorker: boolean; pushManager: boolean; notifications: boolean }): PushBlocker {
	if (env.desktop) return "desktop";
	if (!env.serverPush) return "server";
	if (!env.secure) return "insecure";
	if (!env.serviceWorker || !env.pushManager || !env.notifications) return "browser";
	return null;
}
