/**
 * Messages scheduled for a date and time (`scheduled.*` RPC, internal/scheduled).
 * The engine keeps them, files included, and sends them on time: on the
 * desktop while the app runs (overdue ones at startup), on the web while
 * any session of the user is signed in (otherwise at the next sign-in).
 * Shown as the "Scheduled" list beside the folders.
 */
import { toast } from "@codeatlasdev/ui";
import { call, isDesktop } from "../api";
import { whenText } from "../format";
import { errorText, t } from "../i18n/index.svelte";
import type { Draft, ScheduledItem } from "../types";
import { app } from "./app.svelte";
import { compose } from "./compose.svelte";
import { mail } from "./mail.svelte";

class Scheduled {
	list = $state<ScheduledItem[]>([]);
	/** The item open in the Scheduled list. */
	selected = $state<string | null>(null);
	private token = 0;

	get count() {
		return this.list.length;
	}

	get showing() {
		return mail.virtual === "scheduled" && app.view === "mail";
	}

	async load() {
		const token = ++this.token;
		try {
			const list = await call<ScheduledItem[]>("scheduled.list");
			if (token !== this.token) return;
			this.list = list;
			if (this.selected && !list.some((i) => i.id === this.selected)) this.selected = null;
		} catch {
			// The count refreshes with the next change.
		}
	}

	/** Shows the Scheduled list in place of a folder. */
	open() {
		mail.closeMessage();
		mail.selectNone();
		mail.focused = null;
		mail.virtual = "scheduled";
		app.view = "mail";
		if (compose.visible) compose.hide();
		void this.load();
	}

	/** What the interface says about when scheduled messages go out. */
	get rule(): string {
		return isDesktop ? t("scheduled.ruleDesktop") : t("scheduled.ruleWeb");
	}

	/** Takes a message back to the editor, as it was, files included. */
	async edit(id: string) {
		try {
			const draft = await call<Draft>("scheduled.cancel", { id });
			this.list = this.list.filter((i) => i.id !== id);
			if (this.selected === id) this.selected = null;
			await compose.restore(draft);
			toast.info(t("scheduled.cancelled"));
		} catch (e) {
			toast.error(errorText(e));
			void this.load();
		}
	}

	async reschedule(id: string, sendAt: number) {
		try {
			const item = await call<ScheduledItem>("scheduled.reschedule", { id, sendAt });
			this.list = this.list.map((i) => (i.id === id ? item : i)).sort((a, b) => a.sendAt - b.sendAt);
			toast.success(t("scheduled.rescheduled", { when: whenText(sendAt) }));
		} catch (e) {
			toast.error(errorText(e));
			void this.load();
		}
	}
}

export const scheduled = new Scheduled();

mail.onMailEvent((e) => {
	switch (e.type) {
		case "scheduledChanged":
			void scheduled.load();
			break;
		case "scheduledSent":
			toast.success(t("scheduled.sent", { subject: e.subject || t("message.noSubject") }));
			void scheduled.load();
			break;
		case "scheduledFailed":
			toast.error(t("scheduled.failed", { subject: e.subject || t("message.noSubject") }), { description: errorText(e.error), duration: 10_000 });
			void scheduled.load();
			break;
	}
});

app.onAccountOpen(() => {
	scheduled.selected = null;
	return scheduled.load();
});
