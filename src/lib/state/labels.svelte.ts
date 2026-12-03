/**
 * Labels: IMAP keywords with a name and a colour, defined per account in
 * the local store (`labels.*` RPC, labeling.rs). Renaming never touches the
 * messages: they keep the keyword.
 */
import { toast } from "@codeatlasdev/ui";
import { call } from "../api";
import { errorText, t } from "../i18n/index.svelte";
import { quoteValue } from "../search-query";
import type { Label, LabelColor, LabelState } from "../types";
import { app } from "./app.svelte";
import { confirm } from "./dialogs.svelte";
import { mail, parseKey, type RowKey } from "./mail.svelte";

/** The labels of `keys` in the picker: on all, some or none of them. */
export type LabelMark = "all" | "some" | "none";

class Labels {
	#all = $state<Label[]>([]);
	#owner = $state<string | null>(null);
	/** The server keeps new keywords (`\*` in PERMANENTFLAGS). */
	canCreate = $state(true);
	loaded = $state(false);
	/** The label being created or edited (`LabelEditDialog`); `null` = closed. */
	editing = $state<Partial<Label> | null>(null);
	/** The label picker (`L`) is open. */
	picking = $state(false);
	/** Messages that get the label being created (from the picker). */
	applyTo: RowKey[] = [];

	/** The open account's labels, by name. */
	get list(): Label[] {
		return this.#owner !== null && this.#owner === app.account?.id ? [...this.#all].sort((a, b) => a.name.localeCompare(b.name)) : [];
	}

	byKeyword(keyword: string): Label | undefined {
		const k = keyword.toLowerCase();
		return this.list.find((l) => l.keyword.toLowerCase() === k);
	}

	/** The defined labels on a message, in name order. */
	of(keywords: string[] | undefined): Label[] {
		if (!keywords?.length) return [];
		const set = new Set(keywords.map((k) => k.toLowerCase()));
		return this.list.filter((l) => set.has(l.keyword.toLowerCase()));
	}

	async load() {
		const owner = app.account?.id ?? null;
		this.#owner = owner;
		this.#all = [];
		this.loaded = false;
		try {
			const state = await call<LabelState>("labels.list");
			if (this.#owner !== owner) return;
			this.#all = state.labels;
			this.canCreate = state.canCreate;
			this.loaded = true;
		} catch {
			// The list shows no labels; the next account open tries again.
		}
	}

	startCreate(name = "") {
		if (!this.canCreate) {
			toast.error(t("labels.cannotCreate"));
			return;
		}
		this.editing = { id: "", name, color: undefined };
	}

	/** Creates or edits a label; returns it when saved. */
	async save(label: { id: string; name: string; color: LabelColor }): Promise<Label | null> {
		try {
			const saved = await call<Label>("labels.save", { label: { ...label, keyword: "" } });
			const known = this.#all.some((l) => l.id === saved.id);
			this.#all = known ? this.#all.map((l) => (l.id === saved.id ? saved : l)) : [...this.#all, saved];
			return saved;
		} catch (e) {
			toast.error(errorText(e));
			return null;
		}
	}

	async remove(label: Label) {
		const ok = await confirm({ title: t("labels.deleteTitle", { name: label.name }), description: t("labels.deleteBody"), confirmLabel: t("action.delete"), destructive: true });
		if (!ok) return;
		try {
			await call("labels.delete", { id: label.id });
			this.#all = this.#all.filter((l) => l.id !== label.id);
			const gone = (kw: string[] | undefined) => kw?.filter((k) => k.toLowerCase() !== label.keyword.toLowerCase());
			for (const row of mail.rows.values()) if (row.flags.keywords?.length) row.flags.keywords = gone(row.flags.keywords);
			if (mail.message) mail.message.flags.keywords = gone(mail.message.flags.keywords);
			toast.success(t("labels.deleted", { name: label.name }));
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	/** How `label` sits on `keys`. */
	mark(label: Label, keys: RowKey[]): LabelMark {
		let on = 0;
		for (const k of keys) {
			const row = mail.rows.get(k);
			const open = mail.message && mail.message.folder === parseKey(k).folder && mail.message.uid === parseKey(k).uid ? mail.message : null;
			const kw = (row ?? open)?.flags.keywords ?? [];
			if (kw.some((x) => x.toLowerCase() === label.keyword.toLowerCase())) on++;
		}
		return on === 0 ? "none" : on === keys.length ? "all" : "some";
	}

	/** Puts `label` on all of `keys`, or takes it off when all have it. */
	toggle(label: Label, keys = mail.targets) {
		if (!keys.length) return;
		if (this.mark(label, keys) === "all") return mail.setLabels(keys, [], [label.keyword]);
		return mail.setLabels(keys, [label.keyword], []);
	}

	/** Shows the messages with `label` in every folder. */
	show(label: Label) {
		return mail.runQuery(`label:${quoteValue(label.name)} in:all`);
	}
}

export const labels = new Labels();
mail.labelDefs = () => labels.list;

app.onAccountOpen(() => labels.load());
