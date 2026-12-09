import { expect, test, type Page } from "@playwright/test";
import { alice, goTo, rail, signIn } from "./helpers";

/**
 * Browsers under automation refuse real push subscriptions, so the page's
 * PushManager is replaced by one that makes a real P-256 key pair and
 * keeps the subscription in localStorage, as a browser keeps its own.
 */
function stubPushManager(page: Page) {
	return page.addInitScript(() => {
		const KEY = "e2e-push-subscription";
		type Saved = { endpoint: string; p256dh: string; auth: string; key: string };
		const b64 = (bytes: Uint8Array) => btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
		const unb64 = (s: string) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/") + "==".slice(0, (4 - (s.length % 4)) % 4)), (c) => c.charCodeAt(0));
		const fake = (d: Saved) => ({
			endpoint: d.endpoint,
			options: { userVisibleOnly: true, applicationServerKey: unb64(d.key).buffer },
			toJSON: () => ({ endpoint: d.endpoint, expirationTime: null, keys: { p256dh: d.p256dh, auth: d.auth } }),
			unsubscribe: async () => {
				localStorage.removeItem(KEY);
				return true;
			},
		});
		PushManager.prototype.getSubscription = async function () {
			const saved = localStorage.getItem(KEY);
			return (saved ? fake(JSON.parse(saved) as Saved) : null) as unknown as PushSubscription;
		};
		PushManager.prototype.subscribe = async function (options?: PushSubscriptionOptionsInit) {
			const pair = await crypto.subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, true, ["deriveBits"]);
			const raw = new Uint8Array(await crypto.subtle.exportKey("raw", pair.publicKey));
			const key = new Uint8Array(options?.applicationServerKey as ArrayBuffer);
			const saved: Saved = {
				endpoint: `https://push.example.net/e2e/${Math.random().toString(36).slice(2)}`,
				p256dh: b64(raw),
				auth: b64(crypto.getRandomValues(new Uint8Array(16))),
				key: b64(key),
			};
			localStorage.setItem(KEY, JSON.stringify(saved));
			return fake(saved) as unknown as PushSubscription;
		};
	});
}

/** Waits for the service worker to control the page and returns its registration. */
async function controlled(page: Page) {
	const reg = await page.evaluate(async () => {
		const r = await navigator.serviceWorker.ready;
		return { scope: r.scope, script: r.active?.scriptURL ?? "" };
	});
	await page.waitForFunction(() => navigator.serviceWorker.controller !== null);
	return reg;
}

/** Every URL in the page's caches. */
function cachedUrls(page: Page) {
	return page.evaluate(async () => {
		const urls: string[] = [];
		for (const name of await caches.keys()) {
			for (const request of await (await caches.open(name)).keys()) urls.push(request.url);
		}
		return urls;
	});
}

test("the service worker keeps the app shell and the app opens offline", async ({ page, context, baseURL }) => {
	await page.goto("/");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	const reg = await controlled(page);
	expect(reg.scope).toBe(`${baseURL}/`);
	expect(reg.script).toBe(`${baseURL}/sw.js`);

	const cached = await cachedUrls(page);
	expect(cached).toContain(`${baseURL}/`);
	expect(cached.some((u) => u.includes("/assets/"))).toBe(true);

	await context.setOffline(true);
	await page.reload();
	await expect(page.getByRole("heading", { name: "No connection to the server" })).toBeVisible();
	await expect(page.getByRole("button", { name: "Try again" })).toBeVisible();

	// Back online, it tries again by itself.
	await context.setOffline(false);
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
});

test("mail and the API are never cached", async ({ page, baseURL }) => {
	await signIn(page, alice);
	await controlled(page);
	// Read a message, so mail went through the page.
	await page.getByRole("listbox", { name: "Inbox", exact: true }).getByRole("option").first().click();
	await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
	const cached = await cachedUrls(page);
	expect(cached.length).toBeGreaterThan(0);
	expect(cached.filter((u) => !u.startsWith(`${baseURL}/`) || u.includes("/api/"))).toEqual([]);
});

test("a notification's address opens its message", async ({ page }) => {
	await signIn(page, alice);
	const newest = await page.evaluate(async () => {
		const res = await fetch("api/rpc/messages.list", {
			method: "POST",
			headers: { "content-type": "application/json", "x-lowmail": "1" },
			body: JSON.stringify({ folder: "INBOX", limit: 1 }),
		});
		const list = (await res.json()) as { items: { uid: number; subject: string }[] };
		return list.items[0];
	});
	const hash = new URLSearchParams({ account: alice.email, folder: "INBOX", uid: String(newest.uid) }).toString();
	// A notification clicked with no tab open loads the app on this address.
	await page.goto(`/#open?${hash}`);
	await page.reload();
	await expect(page.getByRole("heading", { level: 1, name: newest.subject })).toBeVisible();
	// The address is cleaned up, so a reload does not open it again.
	await expect.poll(() => page.evaluate(() => location.hash)).toBe("");

	// Another account's notification is ignored.
	const other = new URLSearchParams({ account: "bob@lowmail.test", folder: "INBOX", uid: String(newest.uid) }).toString();
	await page.goto(`/#open?${other}`);
	await page.reload();
	await expect(page.getByRole("listbox", { name: "Inbox", exact: true })).toBeVisible();
	await expect(page.getByRole("heading", { level: 1, name: newest.subject })).toHaveCount(0);
});

test("settings offer notifications with the tab closed", async ({ page }) => {
	await signIn(page, alice);
	await goTo(page, "Settings");
	const closed = page.getByRole("switch", { name: "Notify me even when the tab is closed" });
	await expect(closed).toBeVisible();
	await expect(closed).toBeEnabled();
	await expect(closed).toHaveAttribute("aria-checked", "false");

	const preview = page.getByRole("switch", { name: "Show sender and subject" });
	await expect(preview).toHaveAttribute("aria-checked", "true");
	const saved = page.waitForResponse((r) => r.url().endsWith("/api/rpc/settings.set") && r.ok());
	await preview.click();
	const body = (await saved).request().postDataJSON() as { settings: { pushPreview: boolean } };
	expect(body.settings.pushPreview).toBe(false);
	await expect(preview).toHaveAttribute("aria-checked", "false");
	// Back as it was, for the other tests.
	await preview.click();
	await expect(preview).toHaveAttribute("aria-checked", "true");
});

test("notifications with the tab closed turn on, survive a reload and stop on sign-out", async ({ page, context, baseURL }) => {
	await context.grantPermissions(["notifications"], { origin: baseURL });
	await stubPushManager(page);
	await signIn(page, alice);
	await goTo(page, "Settings");
	const closed = page.getByRole("switch", { name: "Notify me even when the tab is closed" });

	const subscribed = page.waitForResponse((r) => r.url().endsWith("/api/push/subscribe"));
	await closed.click();
	const sent = (await subscribed).request().postDataJSON() as { endpoint: string; keys: { p256dh: string }; strings: { one: string } };
	expect(sent.endpoint).toContain("https://push.example.net/e2e/");
	expect(sent.strings.one).toBe("New message");
	await expect(closed).toHaveAttribute("aria-checked", "true");

	// After a reload the server still knows this browser as alice's.
	await page.reload();
	await goTo(page, "Settings");
	await expect(closed).toHaveAttribute("aria-checked", "true");

	// Signing out removes this browser's subscription.
	const removed = page.waitForResponse((r) => r.url().endsWith("/api/push/unsubscribe") && r.ok());
	await rail(page).getByRole("button", { name: "Account" }).click();
	await page.getByRole("menuitem", { name: "Sign out" }).click();
	expect(((await removed).request().postDataJSON() as { endpoint: string }).endpoint).toBe(sent.endpoint);
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	expect(await page.evaluate(() => localStorage.getItem("e2e-push-subscription"))).toBeNull();

	await signIn(page, alice);
	await goTo(page, "Settings");
	await expect(closed).toHaveAttribute("aria-checked", "false");

	// And the switch turns them off.
	await closed.click();
	await expect(closed).toHaveAttribute("aria-checked", "true");
	const off = page.waitForResponse((r) => r.url().endsWith("/api/push/unsubscribe") && r.ok());
	await closed.click();
	await off;
	await expect(closed).toHaveAttribute("aria-checked", "false");
});
