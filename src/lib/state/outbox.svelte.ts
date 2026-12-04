/**
 * "Undo send": messages the engine holds for a few seconds before sending
 * (crates/lowmail-core/src/outbox.rs). The snackbar counts down the newest
 * one; undo takes it back from the engine and reopens the editor as it was.
 * The engine keeps the timer, so closing the page neither loses a held
 * message nor sends it early. On the desktop every held message remembers
 * its account, so switching accounts neither drops it nor its outcome.
 */
import { toast } from "@codeatlasdev/ui";
import { ApiError, call, callAs, currentAccountId, isDesktop, listenAllAccounts } from "../api";
import { errorText, t } from "../i18n/index.svelte";
import type { Draft, MailEvent, OutboxItem, SendResult } from "../types";
import { app } from "./app.svelte";
import { mail } from "./mail.svelte";

/** Choices of the "Undo send" setting, in seconds (0: off). */
export const UNDO_SEND_CHOICES = [0, 5, 10, 20, 30];

/** Without an event, the outbox is asked this long after the send time. */
const CHECK_AFTER_MS = 15_000;

export interface Held {
	id: string;
	/** The desktop account that holds it (null on the web). */
	accountId: string | null;
	subject: string;
	/** When it goes out, by this page's clock. */
	deadline: number;
	/** Length of the whole hold, for the progress bar. */
	totalMs: number;
	status: "waiting" | "sending" | "undoing";
	/** The snackbar was closed; the message still goes out. */
	hidden: boolean;
}

type ErrorLike = { kind: string; message: string; detail?: string };

/** A failure shown in a toast, until the user opens or closes it. */
interface Failure {
	id: string;
	accountId: string | null;
	savedInDrafts: boolean;
}

const failureToast = (id: string) => `outbox-failed-${id}`;

/** Feedback after a message went out, held or not. */
export function announceSent(result: SendResult) {
	for (const w of result.warnings ?? []) toast.warning(t(`compose.warning.${w}`), { duration: 10_000 });
	toast.success(t("compose.sent"));
	void mail.refreshCounts();
	if (mail.current?.role === "sent" || mail.current?.role === "drafts") mail.refresh();
	void app.loadIdentities();
}

class OutboxState {
	held = $state<Held[]>([]);
	/** The clock the countdown reads, ticking while something waits. */
	now = $state(Date.now());
	private ticker: ReturnType<typeof setInterval> | undefined;
	private checks = new Map<string, ReturnType<typeof setTimeout>>();
	private restore: ((draft: Draft) => Promise<void>) | null = null;
	/** Failure toasts on screen, by toast id. */
	private failures = new Map<string, Failure>();
	private otherAccounts: Promise<() => void> | null = null;

	/** The message the snackbar shows: the newest one not closed. */
	get current(): Held | undefined {
		for (let i = this.held.length - 1; i >= 0; i--) if (!this.held[i].hidden) return this.held[i];
		return undefined;
	}

	/** Messages shown besides the current one. */
	get others() {
		return this.held.filter((h) => !h.hidden).length - 1;
	}

	secondsLeft(h: Held) {
		return Math.max(0, Math.ceil((h.deadline - this.now) / 1000));
	}

	/** Share of the hold already gone, 0 to 1. */
	progress(h: Held) {
		if (h.totalMs <= 0) return 1;
		return Math.min(1, Math.max(0, 1 - (h.deadline - this.now) / h.totalMs));
	}

	/** Set by the editor: reopens a message taken back. */
	onRestore(handler: (draft: Draft) => Promise<void>) {
		this.restore = handler;
	}

	/** Hands a message to the engine to send in `seconds`. Throws when the
	 * engine refuses it, so the editor stays open. `accountId`: the account
	 * it goes out from (a reply from the lists of every account). */
	async hold(draft: Draft, saveCopy: boolean, seconds: number, accountId: string | null = currentAccountId()) {
		const item = await callAs<OutboxItem>(accountId, "messages.sendLater", { draft, saveCopy, delaySeconds: seconds });
		this.track(item.id, accountId, item.subject, item.waitMs, seconds * 1000);
	}

	private track(id: string, accountId: string | null, subject: string, waitMs: number, totalMs: number) {
		const entry: Held = {
			id,
			accountId,
			subject,
			deadline: Date.now() + waitMs,
			totalMs: Math.max(totalMs, waitMs),
			status: waitMs > 0 ? "waiting" : "sending",
			hidden: false,
		};
		this.held = [...this.held.filter((h) => h.id !== id), entry];
		this.now = Date.now();
		this.tick();
		this.scheduleCheck(id, waitMs + CHECK_AFTER_MS);
	}

	private tick() {
		if (this.ticker) return;
		this.ticker = setInterval(() => {
			this.now = Date.now();
			for (const h of this.held) if (h.status === "waiting" && h.deadline <= this.now) h.status = "sending";
			if (!this.held.some((h) => h.status === "waiting")) {
				clearInterval(this.ticker);
				this.ticker = undefined;
			}
		}, 250);
	}

	private forget(id: string) {
		clearTimeout(this.checks.get(id));
		this.checks.delete(id);
		this.held = this.held.filter((h) => h.id !== id);
	}

	/** Opens the message's account first when it is not the one on screen
	 * (desktop), so the editor sends it from the right account. */
	private async reopenIn(accountId: string | null, draft: Draft) {
		if (isDesktop && accountId && accountId !== currentAccountId()) await app.openAccount(accountId);
		await this.restore?.(draft);
	}

	/** Takes the message back and reopens it in the editor. */
	async undo(id = this.current?.id) {
		const h = this.held.find((x) => x.id === id);
		if (!h || h.status !== "waiting") return;
		h.status = "undoing";
		let draft: Draft;
		try {
			draft = await callAs<Draft>(h.accountId, "messages.cancelSend", { id: h.id });
		} catch (e) {
			if (e instanceof ApiError && (e.kind === "notFound" || e.kind === "invalid")) {
				// Already on its way: the "sent" event follows.
				h.status = "sending";
				toast.info(t("outbox.tooLate"));
			} else {
				h.status = h.deadline > Date.now() ? "waiting" : "sending";
				toast.error(errorText(e));
			}
			return;
		}
		this.forget(h.id);
		toast.info(t("outbox.undone"));
		try {
			await this.reopenIn(h.accountId, draft);
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	/** Closes the snackbar; the message still goes out. */
	hide(id = this.current?.id) {
		const h = this.held.find((x) => x.id === id);
		if (h) h.hidden = true;
	}

	/** Reopens a message whose sending failed. */
	async reopen(id: string, accountId: string | null) {
		// Opened, not dismissed: the engine hands it back below.
		this.failures.delete(failureToast(id));
		try {
			const draft = await callAs<Draft>(accountId, "messages.cancelSend", { id });
			await this.reopenIn(accountId, draft);
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	private failed(id: string, accountId: string | null, subject: string, error: ErrorLike, savedInDrafts: boolean) {
		this.forget(id);
		const why = errorText(error);
		// One toast per message, however often it is reported (event, check, reload).
		const toastId = toast.error(t("outbox.failed", { subject: subject.trim() || t("message.noSubject") }), {
			id: failureToast(id),
			description: savedInDrafts ? `${why} ${t("outbox.savedInDrafts")}` : why,
			action: { label: t("outbox.reopen"), onClick: () => void this.reopen(id, accountId) },
			duration: 0,
		});
		this.failures.set(toastId, { id, accountId, savedInDrafts });
		if (savedInDrafts && accountId === currentAccountId()) void mail.refreshCounts();
	}

	/** Failure toasts that left the screen. When the message was saved in
	 * Drafts, the engine forgets it too: the copy in Drafts is the record, and
	 * the failure must not come back on every reload. Without a copy the
	 * engine keeps it, the only one there is, so a reload offers it again. */
	toastsChanged(onScreen: Set<string>) {
		for (const [toastId, f] of this.failures) {
			if (onScreen.has(toastId)) continue;
			this.failures.delete(toastId);
			if (f.savedInDrafts) void callAs(f.accountId, "messages.outboxDismiss", { id: f.id }).catch(() => {});
		}
	}

	/** Engine events about held messages, of the account on screen or, on
	 * the desktop, of another one. */
	handle(e: MailEvent, accountId: string | null = currentAccountId()) {
		if (e.type === "outboxSent") {
			// Another tab may have sent it; only the page that tracks it says so.
			if (!this.held.some((h) => h.id === e.id)) return;
			this.forget(e.id);
			announceSent(e.result);
		} else if (e.type === "outboxFailed") {
			this.failed(e.id, accountId, e.subject, e.error, e.savedInDrafts);
		}
	}

	/** Asks the engine about a message whose event did not arrive (events
	 * off, connection lost). */
	private scheduleCheck(id: string, ms: number) {
		clearTimeout(this.checks.get(id));
		this.checks.set(
			id,
			setTimeout(() => void this.check(id), ms),
		);
	}

	private async check(id: string) {
		this.checks.delete(id);
		const h = this.held.find((x) => x.id === id);
		if (!h) return;
		let items: OutboxItem[];
		try {
			items = await callAs<OutboxItem[]>(h.accountId, "messages.outbox");
		} catch {
			this.scheduleCheck(id, CHECK_AFTER_MS);
			return;
		}
		const item = items.find((i) => i.id === id);
		if (!this.held.some((x) => x.id === id)) return;
		if (!item) {
			this.forget(id);
			announceSent({ messageId: "", saved: true });
		} else if (item.status === "failed") {
			this.failed(id, h.accountId, item.subject, item.error ?? { kind: "internal", message: "" }, item.savedInDrafts);
		} else {
			this.scheduleCheck(id, item.waitMs + CHECK_AFTER_MS);
		}
	}

	/** After an account opens: picks up its messages held before the page
	 * reloaded, and failures nobody saw. Messages of other desktop accounts
	 * stay tracked. */
	async load() {
		const accountId = currentAccountId();
		if (isDesktop && !this.otherAccounts) {
			// The account on screen reaches `handle` through the mail events.
			this.otherAccounts = listenAllAccounts((from, e) => {
				if (from !== currentAccountId() && (e.type === "outboxSent" || e.type === "outboxFailed")) this.handle(e, from);
			});
		}
		for (const id of this.held.filter((h) => h.accountId === accountId).map((h) => h.id)) this.forget(id);
		let items: OutboxItem[];
		try {
			items = await call<OutboxItem[]>("messages.outbox");
		} catch {
			return;
		}
		const fallback = app.settings.undoSendSeconds * 1000;
		for (const item of items) {
			if (item.status === "failed") this.failed(item.id, accountId, item.subject, item.error ?? { kind: "internal", message: "" }, item.savedInDrafts);
			else this.track(item.id, accountId, item.subject, item.waitMs, fallback);
		}
	}
}

export const outbox = new OutboxState();

mail.onMailEvent((e) => outbox.handle(e));
app.onAccountOpen(() => outbox.load());
// Toasts have no "closed" callback: watch the ones on screen instead.
$effect.root(() => {
	$effect(() => {
		outbox.toastsChanged(new Set(toast.items.map((i) => i.id)));
	});
});
