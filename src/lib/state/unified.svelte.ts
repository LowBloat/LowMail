/**
 * unified-followup: the mail of every account at once, on the desktop with
 * two or more accounts ("All inboxes", "All flagged" beside the folders).
 * The other accounts whose password is saved are watched in the background:
 * their new mail updates the merged list, the unread count of the rail, the
 * window title and the tray, and shows a notification. The web has one
 * account per session, so none of this shows there; the code itself does
 * not depend on the shell (`isDesktop` only decides whether it applies).
 */
import { Flag, Mails } from "@lucide/svelte";
import { desktop, isDesktop, isMobile, listenAllAccounts } from "../api";
import { registry } from "../commands";
import { initials } from "../format";
import { t } from "../i18n/index.svelte";
import type { AccountConfig, LabelColor, MailEvent } from "../types";
import { accountColor } from "../unified";
import { app } from "./app.svelte";
import { mail, type MergedView } from "./mail.svelte";

class Unified {
	/** Accounts whose mail can be read without asking for a password. */
	available = $state<string[]>([]);
	private watched = new Set<string>();
	private listening = false;
	private handlers: Array<(account: string, e: MailEvent) => void> = [];
	private trayTimer: ReturnType<typeof setTimeout> | undefined;

	/** The merged lists apply: the desktop app with two or more accounts. */
	get enabled() {
		return isDesktop && app.accounts.length > 1;
	}

	/** The open account and the others with a saved password, in the accounts' order. */
	get accounts(): AccountConfig[] {
		const open = app.account?.id;
		return app.accounts.filter((a) => a.id === open || this.available.includes(a.id));
	}

	showing(view: MergedView) {
		return mail.virtual === view && app.view === "mail";
	}

	open(view: MergedView) {
		return mail.openMerged(view);
	}

	/** How a row of the merged lists names its account. */
	chip(id: string | undefined): { text: string; title: string; color: LabelColor } | null {
		if (!id) return null;
		const a = app.accounts.find((x) => x.id === id);
		const title = a ? a.label || a.email : id;
		return { text: initials({ name: a?.label || a?.name || null, email: a?.email ?? id }), title, color: accountColor(app.accounts.map((x) => x.id), id) };
	}

	/** Lets other state react to the events of accounts not on screen. */
	onOtherEvent(handler: (account: string, e: MailEvent) => void) {
		this.handlers.push(handler);
	}

	/**
	 * After an account opens: finds the other accounts that can be read,
	 * watches them, and counts their unread mail. Accounts without a saved
	 * password stay out (their mail would need the password typed).
	 */
	async start() {
		if (!this.enabled) {
			this.available = [];
			mail.accountUnread.clear();
			mail.updateTitle();
			return;
		}
		if (!this.listening) {
			this.listening = true;
			await listenAllAccounts((account, e) => {
				if (account === app.account?.id) return;
				mail.otherAccountEvent(account, e);
				for (const h of this.handlers) h(account, e);
			}).catch(() => (this.listening = false));
		}
		const open = app.account?.id;
		const found: string[] = [];
		for (const a of app.accounts) {
			if (a.id === open) {
				found.push(a.id);
				continue;
			}
			const saved = await desktop.hasPassword(a.id).catch(() => false);
			if (!saved) continue;
			found.push(a.id);
			if (!this.watched.has(a.id)) {
				try {
					await desktop.watch(a.id);
					this.watched.add(a.id);
				} catch {
					// Cannot sign in now (offline, password changed): left out.
					found.pop();
					continue;
				}
			}
			void mail.loadAccountUnread(a.id);
		}
		this.available = found;
		for (const id of [...mail.accountUnread.keys()]) if (!found.includes(id) || id === open) mail.accountUnread.delete(id);
		mail.updateTitle();
	}

	/** The tray tells the unread mail of every account (desktop, not phones). */
	updateTray() {
		if (!isDesktop || isMobile) return;
		clearTimeout(this.trayTimer);
		this.trayTimer = setTimeout(() => {
			const n = mail.allUnread;
			void desktop.setTrayUnread(n, n > 0 ? t("unified.trayUnread", { n }) : "").catch(() => {});
		}, 300);
	}
}

export const unified = new Unified();

mail.mergedAccounts = () => unified.accounts.map((a) => a.id);
mail.onUnreadChange = () => unified.updateTray();

app.onAccountReady(() => unified.start());

registry.register([
	{
		id: "go.unified",
		group: "go",
		label: () => t("unified.go"),
		keywords: ["all inboxes", "todas as caixas", "unified", "unificada", "accounts", "contas"],
		badge: () => mail.allUnread || undefined,
		icon: Mails,
		shell: "desktop",
		when: () => unified.enabled && !unified.showing("unified"),
		run: () => unified.open("unified"),
	},
	{
		id: "go.flagged",
		group: "go",
		label: () => t("unified.goFlagged"),
		keywords: ["flagged", "sinalizadas", "starred", "estrela", "accounts", "contas"],
		icon: Flag,
		shell: "desktop",
		when: () => unified.enabled && !unified.showing("flagged"),
		run: () => unified.open("flagged"),
	},
]);
