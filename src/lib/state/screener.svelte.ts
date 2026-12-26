/**
 * The screener (internal/service): new senders wait in their own folder until
 * the user allows them (their mail goes to the inbox) or blocks them (to
 * spam). The engine screens; this keeps the settings, the senders waiting
 * and the undo of a decision.
 */
import { toast } from "@codeatlasdev/ui";
import { call } from "../api";
import { displayName } from "../format";
import { errorText, t } from "../i18n/index.svelte";
import type { ScreenerDecision, ScreenerSettings, SenderGroup } from "../types";
import { app } from "./app.svelte";
import { mail } from "./mail.svelte";

class Screener {
	settings = $state<ScreenerSettings | null>(null);
	groups = $state<SenderGroup[]>([]);
	loading = $state(false);
	error = $state<string | null>(null);
	busy = $state<string | null>(null);
	private token = 0;

	/** The Screener folder's path, once it exists. */
	get folder(): string | null {
		return this.settings?.folder ?? null;
	}

	get enabled(): boolean {
		return this.settings?.enabled ?? false;
	}

	/** The Screener folder is the one shown in the list. */
	get showing(): boolean {
		return !!this.folder && mail.folder === this.folder && !mail.searchEverywhere && !mail.query.trim();
	}

	/** Messages waiting, from the folder counter. */
	get waiting(): number {
		const path = this.folder;
		return path ? (mail.folders.find((f) => f.path === path)?.total ?? 0) : 0;
	}

	isScreener(path: string): boolean {
		return !!this.folder && path === this.folder;
	}

	async load() {
		const token = ++this.token;
		this.settings = null;
		this.groups = [];
		try {
			const s = await call<ScreenerSettings>("screener.get");
			if (token === this.token) this.settings = s;
		} catch {
			// Without settings the screener's parts stay hidden.
		}
	}

	async setEnabled(enabled: boolean) {
		try {
			this.settings = await call<ScreenerSettings>("screener.setEnabled", { enabled });
			if (enabled) await mail.loadFolders();
			toast.success(enabled ? t("screener.on") : t("screener.off"));
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	async loadGroups() {
		const token = this.token;
		this.loading = true;
		this.error = null;
		try {
			const groups = await call<SenderGroup[]>("screener.list");
			if (token === this.token) this.groups = groups;
		} catch (e) {
			if (token === this.token) this.error = errorText(e);
		} finally {
			if (token === this.token) this.loading = false;
		}
	}

	/** Allows or blocks a sender, with an undo. */
	async decide(group: SenderGroup, verdict: "allow" | "block") {
		const email = group.sender.email;
		if (this.busy) return;
		this.busy = email;
		const name = displayName(group.sender);
		try {
			const d = await call<ScreenerDecision>("screener.decide", { email, verdict });
			this.groups = this.groups.filter((g) => g.sender.email.toLowerCase() !== email.toLowerCase());
			if (mail.open && group.messages.some((m) => mail.open === `${m.folder}\u0000${m.uid}`)) mail.closeMessage();
			await this.refreshSettings();
			toast.success(verdict === "allow" ? t("screener.allowed", { name }) : t("screener.blocked", { name }), {
				action: { label: t("action.undo"), onClick: () => void this.undo(d) },
				duration: 8000,
			});
		} catch (e) {
			toast.error(errorText(e));
		} finally {
			this.busy = null;
			void mail.refreshCounts();
		}
	}

	async undo(d: ScreenerDecision) {
		try {
			await call("screener.undo", { email: d.email, moved: d.moved });
			toast.success(t("toast.undone"));
			await this.refreshSettings();
			if (this.showing) await this.loadGroups();
		} catch (e) {
			toast.error(errorText(e));
		}
		void mail.refreshCounts();
	}

	/** Takes a sender off the allowed or blocked list. */
	async forget(email: string) {
		try {
			this.settings = await call<ScreenerSettings>("screener.forget", { email });
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	private async refreshSettings() {
		try {
			this.settings = await call<ScreenerSettings>("screener.get");
		} catch {
			// Shown again at the next change.
		}
	}
}

export const screener = new Screener();

app.onAccountOpen(() => screener.load());
mail.onMailEvent((e) => {
	if (e.type === "folderChanged" && screener.isScreener(e.folder) && screener.showing) void screener.loadGroups();
});
