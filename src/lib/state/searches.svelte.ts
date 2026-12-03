/**
 * Saved searches: named texts of the search box, kept per account in the
 * local store (`searches.*` RPC, store.rs), listed under the folders.
 */
import { toast } from "@codeatlasdev/ui";
import { call } from "../api";
import { errorText, t } from "../i18n/index.svelte";
import type { QueryError } from "../search-query";
import type { SavedSearch, SearchScope } from "../types";
import { app } from "./app.svelte";
import { confirm, prompt } from "./dialogs.svelte";
import { mail } from "./mail.svelte";

class SavedSearches {
	list = $state<SavedSearch[]>([]);
	loading = $state(false);
	error = $state<string | null>(null);

	async load() {
		this.loading = true;
		this.error = null;
		try {
			this.list = await call<SavedSearch[]>("searches.list");
		} catch (e) {
			this.list = [];
			this.error = errorText(e);
		} finally {
			this.loading = false;
		}
	}

	/** The saved search the list shows now, if any. */
	get active(): SavedSearch | undefined {
		const q = mail.query.trim();
		return q ? this.list.find((s) => s.query === q && s.scope === mail.filter.scope) : undefined;
	}

	/** Asks for a name and saves `query`. */
	async saveAs(query: string, scope: SearchScope): Promise<boolean> {
		const text = query.trim();
		if (!text) return false;
		const name = await prompt({ title: t("savedSearch.saveTitle"), description: text, label: t("savedSearch.name"), confirmLabel: t("action.save") });
		if (!name?.trim()) return false;
		try {
			const saved = await call<SavedSearch>("searches.save", { search: { id: "", name: name.trim(), query: text, scope } });
			this.list = [...this.list, saved];
			toast.success(t("savedSearch.saved", { name: saved.name }));
			return true;
		} catch (e) {
			toast.error(errorText(e));
			return false;
		}
	}

	async rename(s: SavedSearch) {
		const name = await prompt({ title: t("savedSearch.renameTitle"), label: t("savedSearch.name"), value: s.name, confirmLabel: t("action.rename") });
		if (!name?.trim() || name.trim() === s.name) return;
		try {
			const saved = await call<SavedSearch>("searches.save", { search: { ...$state.snapshot(s), name: name.trim() } });
			this.list = this.list.map((x) => (x.id === saved.id ? saved : x));
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	async remove(s: SavedSearch) {
		const ok = await confirm({ title: t("savedSearch.deleteTitle", { name: s.name }), description: s.query, confirmLabel: t("action.delete"), destructive: true });
		if (!ok) return;
		try {
			await call("searches.delete", { id: s.id });
			this.list = this.list.filter((x) => x.id !== s.id);
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	/** Runs a saved search; a folder that no longer exists is reported. */
	run(s: SavedSearch): QueryError[] {
		const errors = mail.runQuery(s.query, s.scope);
		if (errors.length) toast.error(t("savedSearch.cannotRun", { name: s.name }), { description: errors.map((e) => e.term).join(", ") });
		return errors;
	}
}

export const searches = new SavedSearches();

app.onAccountOpen(() => searches.load());
