/**
 * The webmail's service worker and Web Push, in the page: registers the
 * worker (never in the desktop app), offers to reload when a new build is
 * installed, turns notifications with the tab closed on and off for this
 * browser, and opens the message a notification points at.
 */
import { toast } from "@codeatlasdev/ui";
import { BellOff, BellRing } from "@lucide/svelte";
import { isDesktop, web } from "../api";
import { registry } from "../commands";
import { errorText, t } from "../i18n/index.svelte";
import { base64UrlToBytes, openTarget, parseOpenHash, pushBlocker, sameKey, type OpenTarget, type PushBlocker } from "../push";
import { app } from "./app.svelte";
import { compose } from "./compose.svelte";
import { followups } from "./followups.svelte";
import { keyOf, mail } from "./mail.svelte";

const UPDATE_TOAST = "lowmail-update";
/** How often an open tab asks the server for a new build. */
const UPDATE_EVERY = 30 * 60_000;

const hasWorker = () => typeof navigator !== "undefined" && "serviceWorker" in navigator;

class PushState {
	/** This browser's subscription belongs to the signed-in user. */
	enabled = $state(false);
	busy = $state(false);
	permission = $state<NotificationPermission>(typeof Notification === "undefined" ? "denied" : Notification.permission);
	private registration: ServiceWorkerRegistration | null = null;
	private waiting: ServiceWorker | null = null;
	private reloading = false;

	/** Why push cannot be turned on in this browser, or null. */
	get blocker(): PushBlocker {
		return pushBlocker({
			desktop: isDesktop,
			serverPush: !!app.webConfig?.push,
			secure: typeof window !== "undefined" && window.isSecureContext,
			serviceWorker: hasWorker(),
			pushManager: typeof window !== "undefined" && "PushManager" in window,
			notifications: typeof Notification !== "undefined",
		});
	}

	// ---- service worker ---------------------------------------------------

	/** Registers the service worker: web, production build, secure page. */
	async start() {
		if (isDesktop || !import.meta.env.PROD || !hasWorker() || !window.isSecureContext) return;
		navigator.serviceWorker.addEventListener("controllerchange", () => {
			if (this.reloading) location.reload();
		});
		navigator.serviceWorker.addEventListener("message", (e) => {
			const data = e.data as { type?: string } | null;
			if (data?.type === "lowmail:open") void this.open(openTarget(data));
		});
		try {
			const reg = await navigator.serviceWorker.register("./sw.js", { scope: "./", updateViaCache: "none" });
			this.registration = reg;
			if (reg.waiting && navigator.serviceWorker.controller) this.offerUpdate(reg.waiting);
			reg.addEventListener("updatefound", () => {
				const worker = reg.installing;
				worker?.addEventListener("statechange", () => {
					// Without a controller this is the first install, not an update.
					if (worker.state === "installed" && navigator.serviceWorker.controller) this.offerUpdate(worker);
				});
			});
			let checked = Date.now();
			const check = () => {
				if (Date.now() - checked < 5 * 60_000) return;
				checked = Date.now();
				void reg.update().catch(() => {});
			};
			setInterval(check, UPDATE_EVERY);
			document.addEventListener("visibilitychange", () => {
				if (document.visibilityState === "visible") check();
			});
		} catch {
			// Not fatal: the app works without it, only slower and online.
		}
	}

	private offerUpdate(worker: ServiceWorker) {
		this.waiting = worker;
		toast.info(t("push.update"), { id: UPDATE_TOAST, duration: 0, action: { label: t("push.reload"), onClick: () => void this.applyUpdate() } });
	}

	/** Moves to the new build: the waiting worker takes over and the page reloads. */
	async applyUpdate() {
		if (compose.active && !(await compose.closeAsking())) {
			if (this.waiting) this.offerUpdate(this.waiting);
			return;
		}
		this.reloading = true;
		if (this.waiting) this.waiting.postMessage({ type: "skipWaiting" });
		// If the worker is gone, a plain reload still gets the new build.
		setTimeout(() => location.reload(), 3000);
	}

	// ---- notifications with the tab closed ---------------------------------

	private strings() {
		return { one: t("push.one"), many: t("push.many"), noSubject: t("message.noSubject"), followUp: t("followup.title") };
	}

	private async worker(): Promise<ServiceWorkerRegistration | null> {
		if (this.registration) return this.registration;
		if (!hasWorker()) return null;
		this.registration = (await navigator.serviceWorker.getRegistration("./")) ?? null;
		return this.registration;
	}

	/** After sign-in: is this browser subscribed for this user? A subscription
	 * left by someone else who used this browser is removed. */
	async refresh() {
		this.enabled = false;
		if (this.blocker) return;
		this.permission = Notification.permission;
		const sub = await (await this.worker())?.pushManager.getSubscription();
		if (!sub) return;
		try {
			const status = await web.pushStatus(sub.endpoint);
			if (status.subscribed && sameKey(sub.options.applicationServerKey, status.publicKey) && this.permission === "granted") {
				// Renewed with the current language's words.
				await web.pushSubscribe(sub.toJSON(), this.strings());
				this.enabled = true;
				return;
			}
			await web.pushUnsubscribe(sub.endpoint).catch(() => {});
			await sub.unsubscribe();
		} catch {
			// Unknown: leave it as it is and show it off.
		}
	}

	async enable() {
		if (this.blocker || this.busy) return;
		this.busy = true;
		try {
			this.permission = await Notification.requestPermission();
			if (this.permission !== "granted") {
				toast.error(t("push.blocked.permission"));
				return;
			}
			const reg = await this.worker();
			if (!reg) throw new Error(t("push.blocked.browser"));
			const { publicKey } = await web.pushKey();
			let sub = await reg.pushManager.getSubscription();
			if (sub && !sameKey(sub.options.applicationServerKey, publicKey)) {
				await sub.unsubscribe();
				sub = null;
			}
			sub ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: base64UrlToBytes(publicKey) });
			await web.pushSubscribe(sub.toJSON(), this.strings());
			this.enabled = true;
			toast.success(t("push.enabled"));
		} catch (e) {
			toast.error(t("push.failed"), { description: errorText(e) });
		} finally {
			this.busy = false;
		}
	}

	/** Turns them off for this browser; `quiet` when signing out. */
	async disable(quiet = false) {
		if (this.busy && !quiet) return;
		this.busy = true;
		try {
			const sub = await (await this.worker())?.pushManager.getSubscription();
			if (sub) {
				await web.pushUnsubscribe(sub.endpoint).catch(() => {});
				await sub.unsubscribe();
			}
			this.enabled = false;
			if (!quiet) toast.info(t("push.disabled"));
		} catch (e) {
			if (!quiet) toast.error(errorText(e));
		} finally {
			this.busy = false;
		}
	}

	async toggle(on: boolean) {
		await (on ? this.enable() : this.disable());
	}

	// ---- opening the message of a notification ------------------------------

	/** Opens the message a notification points at, if it is this account's. */
	async open(target: OpenTarget | null) {
		if (!target || !app.signedIn) return;
		if (target.account && app.account && target.account.toLowerCase() !== app.account.email.toLowerCase()) return;
		if (compose.visible) compose.hide();
		// unified-followup: a reminder that came due opens its message wherever it is now.
		if (target.followUp) {
			await followups.openMessage(target.followUp);
			return;
		}
		await mail.openFolder(target.folder);
		await mail.openMessage(keyOf(target.folder, target.uid));
	}

	/** A notification clicked with no tab open started the app on `#open?…`. */
	async openFromAddress() {
		const target = parseOpenHash(location.hash);
		if (!target) return;
		history.replaceState(null, "", location.pathname + location.search);
		await this.open(target);
	}
}

export const push = new PushState();

if (!isDesktop) {
	app.onAccountReady(async () => {
		await push.openFromAddress();
		await push.refresh();
	});
	// Signing out stops notifications on this browser: the next person to
	// sign in here must not get them.
	app.onSignOut(() => push.disable(true));
}

registry.register([
	{
		id: "push.enable",
		group: "app",
		label: () => t("push.enable"),
		keywords: ["notification", "notificação", "aviso", "push", "bell"],
		icon: BellRing,
		shell: "web",
		when: () => !push.blocker && !push.enabled,
		run: () => push.enable(),
	},
	{
		id: "push.disable",
		group: "app",
		label: () => t("push.disable"),
		keywords: ["notification", "notificação", "aviso", "push", "bell"],
		icon: BellOff,
		shell: "web",
		when: () => !push.blocker && push.enabled,
		run: () => push.disable(),
	},
]);
