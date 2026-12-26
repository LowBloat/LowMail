/**
 * unified-followup: follow-up reminders (`followups.*` RPC, internal/followup).
 * "Remind me if nobody replies" is asked in the editor and recorded when the
 * message goes out; "Remind me about this" works on any message, which stays
 * where it is. The engine checks them on the timer loop of scheduled sending,
 * so the same rule applies: on the desktop while the app runs, on the web
 * while a session of the user is signed in. Due reminders make the "Follow
 * up" list beside the folders, a notification and, on the web, a push.
 */
import { toast } from "@codeatlasdev/ui";
import { AlarmClockCheck, MailQuestionMark } from "@lucide/svelte";
import { call, isDesktop } from "../api";
import { registry } from "../commands";
import { dueCount, sortItems } from "../followup";
import { whenText } from "../format";
import { errorText, t } from "../i18n/index.svelte";
import { notify } from "../notify";
import type { FollowUpItem, MessageRef } from "../types";
import { app } from "./app.svelte";
import { callFor, keyOf, mail, parseKey, type RowKey } from "./mail.svelte";
import { unified } from "./unified.svelte";

class FollowUps {
	list = $state<FollowUpItem[]>([]);
	/** The reminder open in the Follow up list. */
	selected = $state<string | null>(null);
	private token = 0;

	/** Reminders in the list now (the count beside "Follow up"). */
	get due() {
		return dueCount(this.list);
	}

	get showing() {
		return mail.virtual === "followup" && app.view === "mail";
	}

	/** What the interface says about when reminders are checked. */
	get rule(): string {
		return isDesktop ? t("followup.ruleDesktop") : t("followup.ruleWeb");
	}

	async load() {
		const token = ++this.token;
		try {
			const list = await call<FollowUpItem[]>("followups.list");
			if (token !== this.token) return;
			this.list = sortItems(list);
			if (this.selected && !list.some((i) => i.id === this.selected)) this.selected = null;
		} catch {
			// The count refreshes with the next change.
		}
	}

	/** Shows the Follow up list in place of a folder. */
	async open() {
		const { compose } = await import("./compose.svelte");
		if (compose.visible) compose.hide();
		mail.closeMessage();
		mail.selectNone();
		mail.focused = null;
		mail.virtual = "followup";
		app.view = "mail";
		void this.load();
	}

	/** "Remind me about this": each of `keys` comes back to the Follow up
	 * list at `at`, without moving. Messages of another account (the merged
	 * lists) get the reminder in their own account. */
	async remind(at: number, keys: RowKey[] = mail.targets) {
		if (!keys.length) return;
		let done = 0;
		for (const k of keys) {
			const { folder, uid, account } = parseKey(k);
			try {
				await callFor(account, "followups.remind", { folder, uid, dueAt: at });
				done++;
			} catch (e) {
				toast.error(errorText(e));
				break;
			}
		}
		if (!done) return;
		toast.success(t("followup.reminded", { n: done, when: whenText(at) }), { description: isDesktop ? undefined : this.rule, duration: isDesktop ? 4000 : 8000 });
		void this.load();
	}

	/** Comes back again at `at`. */
	async later(id: string, at: number) {
		try {
			const item = await call<FollowUpItem>("followups.reschedule", { id, dueAt: at });
			this.list = sortItems(this.list.map((i) => (i.id === id ? item : i)));
			toast.success(t("followup.later", { when: whenText(at) }));
		} catch (e) {
			toast.error(errorText(e));
			void this.load();
		}
	}

	/** Done with it (or no longer wanted): the reminder goes. */
	async done(id: string) {
		try {
			await call("followups.delete", { id });
			this.list = this.list.filter((i) => i.id !== id);
			if (this.selected === id) this.selected = null;
		} catch (e) {
			toast.error(errorText(e));
			void this.load();
		}
	}

	/** Opens the reminder's message where it is now (it may have moved). */
	async openMessage(id: string) {
		try {
			const at = await call<MessageRef>("followups.locate", { id });
			await mail.openFolder(at.folder);
			await mail.openMessage(keyOf(at.folder, at.uid));
		} catch (e) {
			toast.error(t("followup.lost"), { description: errorText(e) });
		}
	}

	/** A reminder came due: says so in the app and, in the background, with a notification. */
	announce(e: { id: string; subject: string }, account?: string) {
		const subject = e.subject || t("message.noSubject");
		const who = account ? unified.chip(account)?.title : undefined;
		const title = who ? t("followup.dueIn", { account: who }) : t("followup.title");
		// Another account's list shows when that account is open.
		if (account) toast.info(t("followup.due", { subject }), { description: title });
		else toast.info(t("followup.due", { subject }), { action: { label: t("followup.show"), onClick: () => void this.open() } });
		void notify(title, subject, account ? undefined : () => void this.openMessage(e.id), `lowmail-followup-${e.id}`);
	}
}

export const followups = new FollowUps();

mail.onMailEvent((e) => {
	if (e.type === "followUpsChanged") void followups.load();
	else if (e.type === "followUpDue") {
		followups.announce(e);
		void followups.load();
	}
});

// Another desktop account's reminder: a notification naming the account.
unified.onOtherEvent((account, e) => {
	if (e.type === "followUpDue") followups.announce(e, account);
});

app.onAccountOpen(() => {
	followups.selected = null;
	followups.list = [];
	return followups.load();
});

registry.register([
	{
		id: "go.followup",
		group: "go",
		label: () => t("followup.go"),
		keywords: ["follow up", "acompanhar", "reminder", "lembrete", "reply", "resposta"],
		badge: () => followups.due || undefined,
		icon: MailQuestionMark,
		when: () => !followups.showing,
		run: () => followups.open(),
	},
	{
		id: "message.remind",
		group: "message",
		label: () => t("followup.remind"),
		keywords: ["remind", "lembrar", "lembrete", "follow up", "acompanhar", "later", "depois"],
		icon: AlarmClockCheck,
		when: () => app.view === "mail" && !mail.listless && mail.targets.length > 0,
		run: () => window.dispatchEvent(new CustomEvent("lm:remind")),
	},
]);
