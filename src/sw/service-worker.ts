/**
 * LowMail's service worker (the webmail only: the desktop app never
 * registers it). Built by the `lowmail-sw` plugin in vite.config.ts into
 * `sw.js` next to index.html, with the build's version and file list.
 *
 * - Keeps the app shell (index.html and the built files) in a cache named
 *   after the build, so the app opens at once and also without a network
 *   (the app then shows its offline screen). A new build installs beside the
 *   old one and waits until the page's "Reload" applies it.
 * - Never answers for the API (`api/`): mail, messages and sessions always
 *   come from the server and are never cached.
 * - Shows Web Push notifications and opens the message on click.
 *
 * It is a classic script without imports; paths are relative to its scope,
 * so the app can live under a sub-path behind a reverse proxy.
 */

declare const __LOWMAIL_VERSION__: string;
declare const __LOWMAIL_SHELL__: string[];

// The parts of the service worker API used here (the project's TypeScript
// setup has the DOM library, not the WebWorker one).
interface SwEvent extends Event {
	waitUntil(promise: Promise<unknown>): void;
}
interface SwFetchEvent extends SwEvent {
	request: Request;
	respondWith(response: Response | Promise<Response>): void;
}
interface SwPushEvent extends SwEvent {
	data: { json(): unknown } | null;
}
interface SwNotificationEvent extends SwEvent {
	notification: Notification;
}
interface SwMessageEvent extends SwEvent {
	data: unknown;
}
interface SwSubscriptionChangeEvent extends SwEvent {
	oldSubscription: PushSubscription | null;
	newSubscription: PushSubscription | null;
}
interface SwWindowClient {
	url: string;
	focused: boolean;
	focus(): Promise<SwWindowClient>;
	postMessage(message: unknown): void;
}
interface SwScope {
	registration: ServiceWorkerRegistration;
	clients: {
		matchAll(options: { type: "window"; includeUncontrolled: boolean }): Promise<SwWindowClient[]>;
		openWindow(url: string): Promise<SwWindowClient | null>;
		claim(): Promise<void>;
	};
	skipWaiting(): Promise<void>;
	addEventListener(type: "install" | "activate", listener: (e: SwEvent) => void): void;
	addEventListener(type: "fetch", listener: (e: SwFetchEvent) => void): void;
	addEventListener(type: "push", listener: (e: SwPushEvent) => void): void;
	addEventListener(type: "notificationclick", listener: (e: SwNotificationEvent) => void): void;
	addEventListener(type: "message", listener: (e: SwMessageEvent) => void): void;
	addEventListener(type: "pushsubscriptionchange", listener: (e: SwSubscriptionChangeEvent) => void): void;
}

/** What the server pushes (crates/lowmail-server/src/push/mod.rs). */
interface PushPayload {
	title?: string;
	body?: string;
	tag?: string;
	account?: string;
	folder?: string;
	uid?: number | null;
	/** A follow-up reminder that came due (its id). */
	followUp?: string;
}

const sw = self as unknown as SwScope;
const PREFIX = "lowmail-shell-";
const CACHE = PREFIX + __LOWMAIL_VERSION__;
const SCOPE = new URL(sw.registration.scope);
const INDEX = new URL("./", SCOPE).href;

/** The path inside the scope ("" for the app itself), or null outside it. */
function inScope(url: URL): string | null {
	if (url.origin !== SCOPE.origin || !url.pathname.startsWith(SCOPE.pathname)) return null;
	return url.pathname.slice(SCOPE.pathname.length);
}

/** Never served from here: the API (mail and sessions), health checks and this worker. */
function passThrough(path: string): boolean {
	return path.startsWith("api/") || path === "api" || path === "healthz" || path === "sw.js";
}

sw.addEventListener("install", (event) => {
	event.waitUntil(
		caches.open(CACHE).then((cache) => cache.addAll(__LOWMAIL_SHELL__.map((path) => new Request(new URL(path, SCOPE).href, { cache: "reload" })))),
	);
	// No skipWaiting: an open page keeps the files it started with until the
	// user reloads ("update available"). The first install activates at once.
});

sw.addEventListener("activate", (event) => {
	event.waitUntil(
		(async () => {
			for (const name of await caches.keys()) {
				if (name.startsWith(PREFIX) && name !== CACHE) await caches.delete(name);
			}
			await sw.clients.claim();
		})(),
	);
});

sw.addEventListener("message", (event) => {
	if ((event.data as { type?: string } | null)?.type === "skipWaiting") void sw.skipWaiting();
});

sw.addEventListener("fetch", (event) => {
	const request = event.request;
	if (request.method !== "GET") return;
	const path = inScope(new URL(request.url));
	if (path === null || passThrough(path)) return;
	if (request.mode === "navigate") {
		// Other pages (a download opened in a tab) go to the server.
		if (path !== "" && path !== "index.html") return;
		event.respondWith(fromCache(INDEX).then((hit) => hit ?? fetch(request)));
		return;
	}
	if (!path.startsWith("assets/") && !__LOWMAIL_SHELL__.includes(path)) return;
	event.respondWith(
		fromCache(request).then(
			(hit) =>
				hit ??
				fetch(request).then(async (response) => {
					// Built files have hashed names and never change: keep the
					// ones loaded later (a lazily loaded part of the app).
					if (response.ok && path.startsWith("assets/")) await (await caches.open(CACHE)).put(request, response.clone());
					return response;
				}),
		),
	);
});

async function fromCache(request: Request | string): Promise<Response | undefined> {
	const cache = await caches.open(CACHE);
	return cache.match(request, { ignoreSearch: true });
}

// ---- Web Push ----

sw.addEventListener("push", (event) => {
	let data: PushPayload = {};
	try {
		data = (event.data?.json() as PushPayload) ?? {};
	} catch {
		// Not ours or damaged: still show something, as browsers require.
	}
	event.waitUntil(showPush(data));
});

async function showPush(data: PushPayload) {
	const windows = await sw.clients.matchAll({ type: "window", includeUncontrolled: true });
	// A tab in front already shows the new mail.
	if (windows.some((w) => w.focused && inScope(new URL(w.url)) !== null)) return;
	await sw.registration.showNotification(data.title || "LowMail", {
		body: data.body ?? "",
		// The page's own notifications use the same tag: one replaces the other.
		tag: data.tag || "lowmail-new",
		icon: new URL("icons/icon-256.png", SCOPE).href,
		data: { account: data.account ?? "", folder: data.folder ?? "", uid: data.uid ?? null, followUp: data.followUp ?? "" },
	});
}

sw.addEventListener("notificationclick", (event) => {
	event.notification.close();
	const target = (event.notification.data ?? {}) as { account?: string; folder?: string; uid?: number | null; followUp?: string };
	event.waitUntil(
		(async () => {
			const open = target.followUp
				? { type: "lowmail:open", account: target.account, folder: "", uid: 0, followUp: target.followUp }
				: target.folder && target.uid
					? { type: "lowmail:open", account: target.account, folder: target.folder, uid: target.uid }
					: null;
			const windows = await sw.clients.matchAll({ type: "window", includeUncontrolled: true });
			const tab = windows.find((w) => inScope(new URL(w.url)) !== null);
			if (tab) {
				await tab.focus();
				if (open) tab.postMessage(open);
				return;
			}
			const url = new URL("./", SCOPE);
			if (open)
				url.hash =
					"open?" +
					new URLSearchParams(
						open.followUp ? { account: open.account ?? "", followUp: open.followUp } : { account: open.account ?? "", folder: open.folder, uid: String(open.uid) },
					).toString();
			await sw.clients.openWindow(url.href);
		})(),
	);
});

/** The browser renewed the subscription: tell the server, with the old one
 * it replaces (that works while the user's session lasts). */
sw.addEventListener("pushsubscriptionchange", (event) => {
	event.waitUntil(
		(async () => {
			const old = event.oldSubscription;
			const key = old?.options.applicationServerKey;
			const fresh = event.newSubscription ?? (key ? await sw.registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key }) : null);
			if (!fresh) return;
			await fetch(new URL("api/push/subscribe", SCOPE).href, {
				method: "POST",
				credentials: "same-origin",
				headers: { "content-type": "application/json", "x-lowmail": "1" },
				body: JSON.stringify({ ...fresh.toJSON(), replaces: old?.endpoint ?? null }),
			});
		})().catch(() => {}),
	);
});
