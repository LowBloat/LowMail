/**
 * Folders, the message list and the open message. Rows are keyed by
 * `folder\u0000uid` so a search across folders works like any folder.
 */
import { toast } from "@codeatlasdev/ui";
import { SvelteMap, SvelteSet } from "svelte/reactivity";
import { call, listen } from "../api";
import { errorText, t } from "../i18n/index.svelte";
import { displayName, folderLabel, whenText } from "../format";
import { notify } from "../notify";
import { parseQuery, resolveFolder, type FolderLike, type LabelLike, type QueryError } from "../search-query";
import { aggregate, messageToOpen, messagesOf as rowsToMessages, rowKeys, withoutMessages, type ConversationRow } from "../conversations";
import type { Filter, Folder, FolderCount, GroupedResults, MailEvent, Message, MessagePage, MessageSummary, SearchScope, Sort } from "../types";
import { app } from "./app.svelte";
import { cache } from "./cache.svelte";
import { confirm } from "./dialogs.svelte";

export type RowKey = string;
export const keyOf = (folder: string, uid: number): RowKey => `${folder}\u0000${uid}`;
export function parseKey(key: RowKey): { folder: string; uid: number } {
	const i = key.lastIndexOf("\u0000");
	return { folder: key.slice(0, i), uid: Number(key.slice(i + 1)) };
}

export function emptyFilter(): Filter {
	return { text: "", scope: "headers", unread: false, flagged: false, answered: false, unanswered: false, since: null, before: null, larger: null };
}

export function filterActive(f: Filter) {
	return !!f.text.trim() || f.unread || f.flagged || f.answered || f.unanswered || !!f.since || !!f.before || !!f.larger || !!f.query;
}

/** Folders as the search language names them (`in:`). */
export function searchFolders(folders: Folder[]): FolderLike[] {
	return folders.filter((f) => f.selectable).map((f) => ({ path: f.path, name: f.name, displayPath: f.displayPath, role: f.role, label: folderLabel(f) }));
}

/** UIDs of `keys` grouped by folder. */
function byFolder(keys: Iterable<RowKey>): Map<string, number[]> {
	const out = new Map<string, number[]>();
	for (const k of keys) {
		const { folder, uid } = parseKey(k);
		if (!out.has(folder)) out.set(folder, []);
		out.get(folder)!.push(uid);
	}
	return out;
}

const ROW_BATCH = 100;

/** A deeply reactive copy, so flag changes on a row update the list. */
function reactive<T>(value: T): T {
	const proxy = $state(value);
	return proxy;
}

class MailState {
	folders = $state<Folder[]>([]);
	foldersLoading = $state(false);
	/** Folder shown in the list; "" while searching every folder. */
	folder = $state("INBOX");
	searchEverywhere = $state(false);
	filter = $state<Filter>(emptyFilter());
	/** The text of the search running now, operators included. */
	query = $state("");
	sort = $state<Sort>({ field: "date", descending: true });

	keys = $state<RowKey[]>([]);
	rows = new SvelteMap<RowKey, MessageSummary>();
	total = $state(0);
	listLoading = $state(false);
	listError = $state<string | null>(null);
	private listToken = 0;
	private pending = new Set<RowKey>();

	selected = new SvelteSet<RowKey>();
	anchor: RowKey | null = null;
	focused = $state<RowKey | null>(null);

	// Grouped by conversation (see conversations.ts): `keys` holds one row per
	// conversation, its first message's key, plus the messages of expanded ones.
	/** Each conversation's messages, its row first, in list order. */
	private groups: RowKey[][] = [];
	/** A conversation's row → its messages; empty when the list is not grouped. */
	conversations = $state.raw(new Map<RowKey, RowKey[]>());
	/** Message → the row of its conversation. */
	private rowOf = new Map<RowKey, RowKey>();
	/** Conversations whose messages are listed under their row. */
	expanded = new SvelteSet<RowKey>();

	open = $state<RowKey | null>(null);
	message = $state<Message | null>(null);
	messageLoading = $state(false);
	messageError = $state<string | null>(null);
	/** Remote images allowed for this message by a click. */
	allowRemote = $state(false);
	/** Raw source of the open message, while its dialog is shown. */
	source = $state<string | null>(null);
	private messageToken = 0;
	private markTimer: ReturnType<typeof setTimeout> | undefined;
	private stopEvents: (() => void) | null = null;
	private refreshTimer: ReturnType<typeof setTimeout> | undefined;
	/** A list that is not a folder ("scheduled": messages waiting to be sent). */
	virtual = $state<"scheduled" | null>(null);
	/** The account's labels, for `label:` (set by labels.svelte.ts). */
	labelDefs: () => LabelLike[] = () => [];

	get current(): Folder | undefined {
		return this.folders.find((f) => f.path === this.folder);
	}

	folderByRole(role: Folder["role"]) {
		return this.folders.find((f) => f.role === role);
	}

	get inboxUnread() {
		return this.folders.find((f) => f.role === "inbox")?.unread ?? 0;
	}

	/** Messages (row keys) the actions apply to: the selected rows in list
	 * order, or the focused row; a collapsed conversation's row stands for all
	 * of its messages. */
	get targets(): RowKey[] {
		const rows = this.selected.size ? this.keys.filter((k) => this.selected.has(k)) : this.focused ? [this.focused] : this.open ? [this.open] : [];
		return this.messagesOf(rows);
	}

	/**
	 * The messages that rows stand for: a collapsed conversation's row is every
	 * message of the conversation in the list, any other row its own message.
	 * Every list action goes through this (`targets` does), so actions on
	 * conversations apply to all their messages.
	 */
	messagesOf(rows: RowKey[]): RowKey[] {
		return rowsToMessages(rows, this.conversations, this.expanded);
	}

	// ---- start ----------------------------------------------------------

	async start() {
		this.stopEvents?.();
		this.stopEvents = null;
		this.reset();
		this.sort = { ...app.settings.sort };
		await Promise.all([this.loadFolders(), cache.load()]);
		await this.openFolder("INBOX");
		try {
			this.stopEvents = await listen(
				(e) => this.onEvent(e),
				() => (app.online = false),
			);
		} catch {
			// Without events the list still refreshes on demand.
		}
	}

	stop() {
		this.stopEvents?.();
		this.stopEvents = null;
	}

	private reset() {
		// Answers still on their way belong to the previous account.
		this.listToken++;
		this.closeMessage();
		this.folders = [];
		this.setGroups(null, []);
		this.rows.clear();
		this.selected.clear();
		this.open = null;
		this.message = null;
		this.focused = null;
		this.filter = emptyFilter();
		this.query = "";
		this.searchEverywhere = false;
		this.virtual = null;
	}

	// ---- folders --------------------------------------------------------

	async loadFolders() {
		this.foldersLoading = true;
		try {
			this.folders = await call<Folder[]>("folders.list", { counts: true });
		} catch (e) {
			toast.error(errorText(e));
		} finally {
			this.foldersLoading = false;
		}
		this.updateTitle();
	}

	applyCounts(counts: FolderCount[]) {
		for (const c of counts) {
			const f = this.folders.find((x) => x.path === c.path);
			if (f) {
				f.total = c.total;
				f.unread = c.unread;
			}
		}
		this.updateTitle();
	}

	private adjustUnread(folder: string, delta: number) {
		const f = this.folders.find((x) => x.path === folder);
		if (f) f.unread = Math.max(0, f.unread + delta);
		this.updateTitle();
	}

	updateTitle() {
		const n = this.inboxUnread;
		document.title = n > 0 ? `(${n}) ${app.productName}` : app.productName;
	}

	async refreshCounts(paths?: string[]) {
		const list = paths ?? this.folders.filter((f) => f.selectable).map((f) => f.path);
		if (!list.length) return;
		try {
			this.applyCounts(await call<FolderCount[]>("folders.counts", { paths: list }));
		} catch {
			// Counters refresh again on the next change.
		}
	}

	// ---- list -----------------------------------------------------------

	async openFolder(path: string, keepFilter = false) {
		this.folder = path;
		this.searchEverywhere = false;
		this.virtual = null;
		if (!keepFilter) {
			this.filter = emptyFilter();
			this.query = "";
		}
		this.selected.clear();
		this.anchor = null;
		this.focused = null;
		this.closeMessage();
		app.view = "mail";
		await this.loadList();
	}

	async loadList(keepPosition = false) {
		const token = ++this.listToken;
		this.listLoading = true;
		this.listError = null;
		// With a local copy (cache.svelte.ts) its answer shows at once, until
		// the server's comes.
		let settled = false;
		const quick = <T>(method: string, args: Record<string, unknown>, show: (found: T) => void) => {
			if (!cache.enabled) return;
			call<T | null>(method, { ...args, cached: true }).then(
				(found) => {
					if (found && !settled && token === this.listToken) show(found);
				},
				() => {},
			);
		};
		try {
			const group = this.groupable;
			if (this.searchEverywhere) {
				const filter = $state.snapshot(this.filter);
				const args = group ? { filter, group } : { filter };
				const results = (found: GroupedResults | MessageSummary[]) => (Array.isArray(found) ? { items: found, threads: null } : found);
				quick<GroupedResults | MessageSummary[]>("messages.searchAll", args, (found) => this.showResults(results(found)));
				const found = results(await call<GroupedResults | MessageSummary[]>("messages.searchAll", args));
				if (token !== this.listToken) return;
				settled = true;
				this.showResults(found);
				if (!cache.enabled) app.online = true;
			} else {
				const folder = this.folder;
				const args = {
					folder,
					offset: 0,
					limit: app.settings.pageSize || ROW_BATCH,
					sort: $state.snapshot(this.sort),
					filter: $state.snapshot(this.filter),
					...(group ? { group } : {}),
				};
				quick<MessagePage>("messages.list", args, (page) => this.showPage(folder, page, keepPosition));
				const page = await call<MessagePage>("messages.list", args);
				if (token !== this.listToken) return;
				settled = true;
				this.showPage(folder, page, keepPosition);
				app.online = !page.offline;
				cache.serverDown = !!page.offline;
			}
		} catch (e) {
			if (token === this.listToken) this.listError = errorText(e);
		} finally {
			if (token === this.listToken) this.listLoading = false;
		}
	}

	private showResults(found: { items: MessageSummary[]; threads: number[][] | null }) {
		const items = found.items;
		this.rows.clear();
		for (const m of items) this.rows.set(keyOf(m.folder, m.uid), reactive(m));
		const keys = items.map((m) => keyOf(m.folder, m.uid));
		this.setGroups(found.threads?.map((t) => t.map((i) => keys[i])) ?? null, keys);
		this.total = items.length;
		this.keepSelection();
	}

	private showPage(folder: string, page: MessagePage, keepPosition: boolean) {
		const keep = keepPosition ? new Map(this.rows) : null;
		this.rows.clear();
		for (const m of page.items) this.rows.set(keyOf(folder, m.uid), reactive(m));
		const keys = page.uids.map((u) => keyOf(folder, u));
		this.setGroups(page.threads?.map((t) => t.map((u) => keyOf(folder, u))) ?? null, keys);
		// Rows already known keep showing while the visible range reloads.
		if (keep) for (const k of keys) if (!this.rows.has(k) && keep.has(k)) this.rows.set(k, keep.get(k)!);
		this.total = page.total;
		const f = this.folders.find((x) => x.path === folder);
		// The copy may hold only part of the folder.
		if (f && !filterActive(this.filter) && !page.cached && !page.offline) f.total = page.total;
		this.keepSelection();
	}

	private keepSelection() {
		const present = new Set(this.keys);
		for (const k of [...this.selected]) if (!present.has(k)) this.selected.delete(k);
		// The cursor stays on its message, or on the row of its conversation.
		const focus = this.focused && this.rowFor(this.focused);
		this.focused = focus && present.has(focus) ? focus : null;
	}

	/** Loads the summaries of rows `from..to` that are not loaded yet (all the
	 * messages of a collapsed conversation, which its row sums up). */
	async ensureRows(from: number, to: number) {
		const lacking = (k: RowKey) => !this.rows.has(k) && !this.pending.has(k);
		const visible = this.keys.slice(Math.max(0, from), to);
		const missing = this.messagesOf(visible).filter(lacking);
		if (!missing.length) return;
		// Fetch a whole batch around the gap, so scrolling stays smooth.
		const start = Math.max(0, from) + visible.findIndex((row) => this.messagesOf([row]).some(lacking));
		const batch = this.messagesOf(this.keys.slice(start, start + ROW_BATCH)).filter(lacking).slice(0, ROW_BATCH * 5);
		batch.forEach((k) => this.pending.add(k));
		const token = this.listToken;
		try {
			for (const [folder, uids] of byFolder(batch)) {
				const items = await call<MessageSummary[]>("messages.summaries", { folder, uids });
				if (token !== this.listToken) return;
				for (const m of items) this.rows.set(keyOf(folder, m.uid), reactive(m));
			}
		} catch {
			// Rows stay as placeholders; scrolling again retries.
		} finally {
			batch.forEach((k) => this.pending.delete(k));
		}
	}

	/**
	 * Runs the text of the search box (`search-query.ts`): `in:` picks the
	 * folder or every folder, the rest becomes the filter. Text with mistakes
	 * does not run; the mistakes are returned for the interface to show.
	 */
	runQuery(text: string, scope: SearchScope = this.filter.scope): QueryError[] {
		const parsed = parseQuery(text, new Date(), this.labelDefs());
		const errors = [...parsed.errors];
		let folder = this.folder || "INBOX";
		if (parsed.folder !== null) {
			const path = resolveFolder(parsed.folder, searchFolders(this.folders));
			if (path) folder = path;
			else errors.push({ code: "noFolder", term: `in:${parsed.folder}` });
		}
		if (errors.length) return errors;
		const trimmed = text.trim();
		if (!trimmed) {
			this.clearSearch();
			return [];
		}
		this.query = trimmed;
		this.folder = folder;
		this.virtual = null;
		this.searchEverywhere = parsed.everywhere;
		this.filter = { ...emptyFilter(), scope, query: parsed.query };
		this.selected.clear();
		this.anchor = null;
		this.focused = null;
		this.closeMessage();
		app.view = "mail";
		void this.loadList();
		return [];
	}

	clearSearch() {
		this.filter = emptyFilter();
		this.query = "";
		this.searchEverywhere = false;
		if (!this.folder) this.folder = "INBOX";
		void this.loadList();
	}

	setSort(sort: Sort) {
		this.sort = sort;
		void app.saveSettings({ sort });
		void this.loadList();
	}

	refresh() {
		void this.loadList(true);
		void this.refreshCounts();
	}

	// ---- selection ------------------------------------------------------

	click(key: RowKey, e: { shiftKey: boolean; ctrlKey: boolean; metaKey: boolean }) {
		if (e.shiftKey && this.anchor) {
			const a = this.keys.indexOf(this.anchor);
			const b = this.keys.indexOf(key);
			if (a >= 0 && b >= 0) {
				if (!(e.ctrlKey || e.metaKey)) this.selected.clear();
				for (let i = Math.min(a, b); i <= Math.max(a, b); i++) this.selected.add(this.keys[i]);
				this.focused = key;
				return;
			}
		}
		if (e.ctrlKey || e.metaKey) {
			const openRow = this.open && this.rowFor(this.open);
			if (this.selected.size === 0 && openRow && openRow !== key) this.selected.add(openRow);
			if (this.selected.has(key)) this.selected.delete(key);
			else this.selected.add(key);
			this.anchor = key;
			this.focused = key;
			return;
		}
		this.selected.clear();
		this.anchor = key;
		this.focused = key;
		void this.openRow(key);
	}

	toggle(key: RowKey) {
		if (this.selected.has(key)) this.selected.delete(key);
		else this.selected.add(key);
		this.anchor = key;
	}

	selectAll() {
		for (const k of this.keys) this.selected.add(k);
	}

	selectNone() {
		this.selected.clear();
	}

	/** Moves the cursor (keyboard j/k or arrows). */
	move(step: number, extend = false) {
		if (!this.keys.length) return;
		const current = this.focused ?? (this.open && this.rowFor(this.open));
		let i = current ? this.keys.indexOf(current) : -1;
		i = Math.min(this.keys.length - 1, Math.max(0, i + step));
		const key = this.keys[i];
		if (extend) {
			this.selected.add(current ?? key);
			this.selected.add(key);
		} else {
			this.selected.clear();
		}
		this.focused = key;
		this.anchor = key;
		if (!extend && app.settings.layout !== "list") void this.openRow(key);
	}

	// ---- conversations --------------------------------------------------

	/** Grouped by conversation in this folder or search (Drafts never is). */
	get groupable() {
		return app.settings.groupConversations && (this.searchEverywhere || this.folderByRole("drafts")?.path !== this.folder);
	}

	/** Groups the list by conversation, or shows every message on its own row. */
	setGrouping(on: boolean) {
		if (app.settings.groupConversations === on) return;
		void app.saveSettings({ groupConversations: on });
		this.selected.clear();
		this.anchor = null;
		this.expanded.clear();
		void this.loadList(true);
	}

	/** Shows the list as these conversations (`null`: one row per message). */
	private setGroups(groups: RowKey[][] | null, flat: RowKey[] = []) {
		if (!groups) {
			this.groups = [];
			this.rowOf = new Map();
			this.conversations = new Map();
			this.expanded.clear();
			this.keys = flat;
			return;
		}
		const conversations = new Map<RowKey, RowKey[]>();
		const rowOf = new Map<RowKey, RowKey>();
		for (const g of groups) {
			conversations.set(g[0], g);
			for (const k of g) rowOf.set(k, g[0]);
		}
		// An expanded conversation stays so when another message now leads it.
		for (const k of [...this.expanded]) {
			const row = rowOf.get(k);
			if (row === k && (conversations.get(k)?.length ?? 0) > 1) continue;
			this.expanded.delete(k);
			if (row && (conversations.get(row)?.length ?? 0) > 1) this.expanded.add(row);
		}
		this.groups = groups;
		this.rowOf = rowOf;
		this.conversations = conversations;
		this.keys = rowKeys(groups, this.expanded);
	}

	/** The row that shows a message: its own, or its collapsed conversation's. */
	rowFor(key: RowKey): RowKey {
		if (!this.conversations.size) return key;
		const row = this.rowOf.get(key);
		return row && !this.expanded.has(row) ? row : key;
	}

	/** Messages in the conversation whose row is `key` (1 for a lone message). */
	countOf(key: RowKey): number {
		return this.conversations.get(key)?.length ?? 1;
	}

	/** A message listed under its expanded conversation's row. */
	isInside(key: RowKey): boolean {
		const row = this.conversations.size ? this.rowOf.get(key) : undefined;
		return !!row && row !== key;
	}

	/** What a row shows: its message, or the sum of a collapsed conversation
	 * (`recipients`: name the people written to, as Sent and Drafts do). */
	summaryOf(key: RowKey, recipients = false): MessageSummary | ConversationRow | undefined {
		const list = this.conversations.get(key);
		if (!list || list.length < 2 || this.expanded.has(key)) return this.rows.get(key);
		return aggregate(this.loaded(list), list.length, recipients);
	}

	/** The loaded messages of the conversation of `key`, when it has several. */
	conversationOf(key: RowKey): MessageSummary[] {
		const row = this.conversations.size ? this.rowOf.get(key) : undefined;
		const list = row ? this.conversations.get(row) : undefined;
		return list && list.length > 1 ? this.loaded(list) : [];
	}

	private loaded(keys: RowKey[]): MessageSummary[] {
		return keys.map((k) => this.rows.get(k)).filter((m): m is MessageSummary => !!m);
	}

	/**
	 * Lists the messages of the conversation at `key` (the cursor) under its
	 * row, or folds them back (the cursor goes back to the row). Returns
	 * whether there was a conversation to do it to.
	 */
	expand(open: boolean, key = this.focused): boolean {
		if (!key || !this.conversations.size) return false;
		const row = this.rowOf.get(key) ?? key;
		const list = this.conversations.get(row);
		if (!list || list.length < 2) return false;
		if (open) this.expanded.add(row);
		else {
			this.expanded.delete(row);
			for (const k of list) if (k !== row) this.selected.delete(k);
			if (this.focused && this.focused !== row && list.includes(this.focused)) {
				this.focused = row;
				this.anchor = row;
			}
		}
		this.keys = rowKeys(this.groups, this.expanded);
		return true;
	}

	/** Opens a row; a collapsed conversation opens on its oldest unread message, else its latest. */
	openRow(key: RowKey) {
		const list = this.conversations.get(key);
		if (list && list.length > 1 && !this.expanded.has(key)) {
			const pick = messageToOpen(this.loaded(list));
			return this.openMessage(pick ? keyOf(pick.folder, pick.uid) : key);
		}
		return this.openMessage(key);
	}

	// ---- reading --------------------------------------------------------

	closeMessage() {
		clearTimeout(this.markTimer);
		this.messageToken++;
		this.open = null;
		this.message = null;
		this.messageError = null;
		this.messageLoading = false;
		this.allowRemote = false;
		this.source = null;
	}

	private trustsSender(m: { from: { email: string }[] }) {
		const mode = app.settings.showImages;
		if (mode === "always") return true;
		if (mode === "never") return false;
		const from = m.from[0]?.email.toLowerCase();
		return !!from && (app.settings.trustedSenders.includes(from) || app.isMine(from));
	}

	async openMessage(key: RowKey, allowRemote?: boolean) {
		clearTimeout(this.markTimer);
		const token = ++this.messageToken;
		const { folder, uid } = parseKey(key);
		const summary = this.rows.get(key);
		// Drafts open in the editor.
		const draftsFolder = this.folderByRole("drafts")?.path;
		if (folder === draftsFolder || summary?.flags.draft) {
			const { compose } = await import("./compose.svelte");
			await compose.open("draft", { folder, uid });
			return;
		}
		this.open = key;
		this.focused = this.rowFor(key);
		this.messageError = null;
		this.messageLoading = true;
		if (this.message && keyOf(this.message.folder, this.message.uid) !== key) this.message = null;
		const remote = allowRemote ?? (summary ? this.trustsSender(summary) : false);
		this.allowRemote = remote;
		const delay = app.settings.markReadDelay;
		try {
			const m = await call<Message>("messages.get", { folder, uid, allowRemote: remote, markSeen: delay === 0 });
			if (token !== this.messageToken) return;
			if (allowRemote === undefined && !remote && this.trustsSender(m) && m.remoteContent) {
				// The sender is trusted but the summary was not loaded: ask again with images.
				// The second load does the rest (read flag, receipt), once.
				if (summary && !summary.flags.seen && delay === 0) {
					summary.flags.seen = true;
					this.adjustUnread(folder, -1);
				}
				void this.openMessage(key, true);
				return;
			}
			this.message = m;
			const wasUnread = summary && !summary.flags.seen;
			if (delay === 0 && wasUnread && m.flags.seen) {
				summary.flags.seen = true;
				this.adjustUnread(folder, -1);
			} else if (delay > 0 && !m.flags.seen && !cache.offline) {
				this.markTimer = setTimeout(() => {
					if (this.open === key) void this.setFlags([key], { seen: true });
				}, delay * 1000);
			}
			if (m.receiptTo && !m.flags.keywords?.some((k) => k.toLowerCase() === "$mdnsent") && app.settings.readReceipts === "always") {
				void this.sendReceipt();
			}
		} catch (e) {
			if (token === this.messageToken) this.messageError = errorText(e);
		} finally {
			if (token === this.messageToken) this.messageLoading = false;
		}
	}

	showImages(always = false) {
		if (!this.open || !this.message) return;
		if (always) {
			const from = this.message.from[0]?.email.toLowerCase();
			if (from && !app.settings.trustedSenders.includes(from)) {
				void app.saveSettings({ trustedSenders: [...app.settings.trustedSenders, from] });
			}
		}
		void this.openMessage(this.open, true);
	}

	/** Shows the raw message (headers and MIME parts) of the open message. */
	async viewSource() {
		const m = this.message;
		if (!m) return;
		try {
			const res = await call<{ source: string }>("messages.source", { folder: m.folder, uid: m.uid });
			if (this.message === m) this.source = res.source;
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	async sendReceipt() {
		const m = this.message;
		if (!m) return;
		try {
			await call("messages.sendReceipt", { folder: m.folder, uid: m.uid });
			m.flags.keywords = [...(m.flags.keywords ?? []), "$MDNSent"];
			toast.success(t("message.receiptSent"));
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	// ---- actions --------------------------------------------------------

	async setFlags(keys: RowKey[], change: { seen?: boolean; flagged?: boolean }) {
		if (!keys.length || cache.blocked()) return;
		const before = new Map(keys.map((k) => [k, this.rows.get(k)?.flags ? { ...this.rows.get(k)!.flags } : null]));
		for (const k of keys) {
			const row = this.rows.get(k);
			if (!row) continue;
			if (change.seen !== undefined && row.flags.seen !== change.seen) {
				row.flags.seen = change.seen;
				this.adjustUnread(row.folder, change.seen ? -1 : 1);
			}
			if (change.flagged !== undefined) row.flags.flagged = change.flagged;
		}
		if (this.message && keys.includes(keyOf(this.message.folder, this.message.uid))) {
			if (change.seen !== undefined) this.message.flags.seen = change.seen;
			if (change.flagged !== undefined) this.message.flags.flagged = change.flagged;
		}
		try {
			for (const [folder, uids] of byFolder(keys)) await call("messages.flags", { folder, uids, change });
		} catch (e) {
			toast.error(errorText(e));
			for (const [k, flags] of before) {
				const row = this.rows.get(k);
				if (row && flags) row.flags = flags;
			}
			void this.refreshCounts();
		}
	}

	toggleRead(keys = this.targets) {
		const anyUnread = keys.some((k) => this.rows.get(k)?.flags.seen === false);
		return this.setFlags(keys, { seen: anyUnread });
	}

	toggleFlag(keys = this.targets) {
		const anyUnflagged = keys.some((k) => !this.rows.get(k)?.flags.flagged);
		return this.setFlags(keys, { flagged: anyUnflagged });
	}

	/** Removes rows from the list and opens the next one, as mail apps do. */
	private removeRows(keys: RowKey[]) {
		const gone = new Set(keys);
		const openGone = this.open !== null && gone.has(this.open);
		// The next row: the first one kept at or after the cursor, else the
		// last one kept before it.
		const before = this.keys;
		const cursor = this.focused ?? (this.open && this.rowFor(this.open));
		const at = cursor ? before.indexOf(cursor) : -1;
		// Grouped: a conversation that loses its first message goes on under its next one.
		const regrouped = this.conversations.size ? withoutMessages(this.groups, gone) : null;
		const survivor = (k: RowKey) => (gone.has(k) ? (regrouped?.renamed.get(k) ?? null) : k);
		let next: RowKey | null = null;
		if (at >= 0) {
			next = before.slice(at).map(survivor).find((k) => k !== null) ?? [...before.slice(0, at)].reverse().map(survivor).find((k) => k !== null) ?? null;
		}
		for (const k of keys) {
			const row = this.rows.get(k);
			if (row && !row.flags.seen) this.adjustUnread(row.folder, -1);
			const f = row && this.folders.find((x) => x.path === row.folder);
			if (f) f.total = Math.max(0, f.total - 1);
		}
		if (regrouped) {
			for (const [from, to] of regrouped.renamed) if (this.expanded.delete(from)) this.expanded.add(to);
			this.setGroups(regrouped.groups);
		} else {
			this.keys = this.keys.filter((k) => !gone.has(k));
		}
		this.total = Math.max(0, this.total - keys.length);
		for (const k of keys) {
			this.selected.delete(k);
			this.rows.delete(k);
		}
		next ??= this.keys[0] ?? null;
		this.focused = next;
		if (openGone) {
			if (next && app.settings.layout !== "list") void this.openRow(next);
			else this.closeMessage();
		}
	}

	/** Runs a move-like action, then offers to undo it when the server said
	 * where the messages went (COPYUID). */
	private async run(keys: RowKey[], action: (folder: string, uids: number[]) => Promise<unknown>, done?: string) {
		if (!keys.length || cache.blocked()) return;
		this.removeRows(keys);
		const moves: { from: string; to: string; uids: number[] }[] = [];
		try {
			for (const [folder, uids] of byFolder(keys)) {
				const moved = (await action(folder, uids)) as { folder?: string; uids?: number[] } | null;
				if (moved?.folder && moved.uids?.length) moves.push({ from: folder, to: moved.folder, uids: moved.uids });
			}
			if (done) {
				const undo = moves.length ? { label: t("action.undo"), onClick: () => void this.undo(moves) } : undefined;
				toast.success(done, { action: undo, duration: undo ? 8000 : 4000 });
			}
		} catch (e) {
			toast.error(errorText(e));
			void this.loadList(true);
		}
		void this.refreshCounts();
	}

	private async undo(moves: { from: string; to: string; uids: number[] }[]) {
		try {
			for (const m of moves) await call("messages.move", { folder: m.to, uids: m.uids, dest: m.from });
			toast.success(t("toast.undone"));
		} catch (e) {
			toast.error(errorText(e));
		}
		void this.loadList(true);
		void this.refreshCounts();
	}

	async remove(keys = this.targets, permanent = false) {
		const n = keys.length;
		if (!n || cache.blocked()) return;
		const inTrash = keys.every((k) => parseKey(k).folder === this.folderByRole("trash")?.path);
		const forGood = permanent || inTrash || !this.folderByRole("trash");
		if (forGood && app.settings.confirmPermanentDelete) {
			const ok = await confirm({
				title: t("confirm.deleteForever.title", { n }),
				description: t("confirm.deleteForever.body"),
				confirmLabel: t("action.deleteForever"),
				destructive: true,
			});
			if (!ok) return;
		}
		await this.run(keys, (folder, uids) => call("messages.delete", { folder, uids, permanent: forGood }), forGood ? t("toast.deleted", { n }) : t("toast.trashed", { n }));
	}

	async moveTo(dest: string, keys = this.targets) {
		const moving = keys.filter((k) => parseKey(k).folder !== dest);
		const target = this.folders.find((f) => f.path === dest);
		await this.run(moving, (folder, uids) => call("messages.move", { folder, uids, dest }), t("toast.moved", { n: moving.length, folder: target?.name ?? dest }));
	}

	async copyTo(dest: string, keys = this.targets) {
		if (cache.blocked()) return;
		try {
			for (const [folder, uids] of byFolder(keys)) await call("messages.copy", { folder, uids, dest });
			toast.success(t("toast.copied", { n: keys.length }));
			void this.refreshCounts([dest]);
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	async archive(keys = this.targets) {
		const archive = this.folderByRole("archive")?.path;
		await this.run(keys.filter((k) => parseKey(k).folder !== archive), (folder, uids) => call("messages.archive", { folder, uids }), t("toast.archived", { n: keys.length }));
		if (!archive) void this.loadFolders();
	}

	async junk(isJunk: boolean, keys = this.targets) {
		await this.run(keys, (folder, uids) => call("messages.junk", { folder, uids, junk: isJunk }), isJunk ? t("toast.junk", { n: keys.length }) : t("toast.notJunk", { n: keys.length }));
		if (!this.folderByRole("junk")) void this.loadFolders();
	}

	// ---- labels and snooze (labels-snooze-schedule) ----------------------

	/** Adds and removes labels (keywords) on `keys`, showing the change at once. */
	async setLabels(keys: RowKey[], add: string[], remove: string[]) {
		if (!keys.length || (!add.length && !remove.length) || cache.blocked()) return;
		const change = (kw: string[] | undefined) => [...(kw ?? []).filter((k) => !remove.includes(k) && !add.includes(k)), ...add];
		const before = new Map(keys.map((k) => [k, this.rows.get(k)?.flags.keywords]));
		const openKey = this.message ? keyOf(this.message.folder, this.message.uid) : null;
		const openBefore = this.message?.flags.keywords;
		for (const k of keys) {
			const row = this.rows.get(k);
			if (row) row.flags.keywords = change(row.flags.keywords);
		}
		if (this.message && openKey && keys.includes(openKey)) this.message.flags.keywords = change(this.message.flags.keywords);
		try {
			for (const [folder, uids] of byFolder(keys)) await call("messages.labels", { folder, uids, add, remove });
		} catch (e) {
			toast.error(errorText(e));
			for (const [k, kw] of before) {
				const row = this.rows.get(k);
				if (row) row.flags.keywords = kw;
			}
			if (this.message && openKey && keys.includes(openKey)) this.message.flags.keywords = openBefore;
		}
	}

	/** Snoozes `keys` until `until` (ms): they go to the Snoozed folder and
	 * come back unread at that time. */
	async snooze(until: number, keys = this.targets) {
		const n = keys.length;
		if (!n || cache.blocked()) return;
		const when = whenText(until);
		const snoozed = this.folderByRole("snoozed")?.path;
		const inSnoozed = !!snoozed && keys.every((k) => parseKey(k).folder === snoozed);
		if (inSnoozed) {
			// A new time; the messages stay where they are.
			try {
				for (const [folder, uids] of byFolder(keys)) await call("messages.snooze", { folder, uids, until });
				for (const k of keys) {
					const row = this.rows.get(k);
					if (row) row.snooze = { until, back: false };
				}
				toast.success(t("snooze.done", { n, when }));
			} catch (e) {
				toast.error(errorText(e));
			}
			return;
		}
		await this.run(keys, (folder, uids) => call("messages.snooze", { folder, uids, until }), t("snooze.done", { n, when }));
		if (!snoozed) void this.loadFolders();
	}

	/** Moves snoozed messages back to where they came from, now. */
	async unsnooze(keys = this.targets) {
		await this.run(keys, (folder, uids) => call("messages.unsnooze", { folder, uids }), t("snooze.undone", { n: keys.length }));
	}

	// ---- events ---------------------------------------------------------

	private eventHandlers: Array<(e: MailEvent) => void> = [];

	/** Lets other state (the outbox) react to the engine's events too. */
	onMailEvent(handler: (e: MailEvent) => void) {
		this.eventHandlers.push(handler);
	}

	private onEvent(e: MailEvent) {
		for (const handler of this.eventHandlers) handler(e);
		switch (e.type) {
			case "newMail": {
				this.applyCounts([{ path: e.folder, total: (this.folders.find((f) => f.path === e.folder)?.total ?? 0) + e.latest.length, unread: e.unread }]);
				if (this.folder === e.folder && !this.searchEverywhere) this.scheduleRefresh();
				if (app.settings.notifications && e.latest.length) {
					const first = e.latest[0];
					const title = e.latest.length === 1 ? displayName(first.from[0]) || t("notify.newMail") : t("notify.newMessages", { n: e.latest.length });
					const body = e.latest.length === 1 ? first.subject || t("message.noSubject") : e.latest.map((m) => `${displayName(m.from[0])}: ${m.subject}`).slice(0, 3).join("\n");
					void notify(title, body, () => {
						void this.openFolder(e.folder).then(() => this.openMessage(keyOf(e.folder, first.uid)));
					});
				}
				break;
			}
			case "folderChanged":
				if (this.folder === e.folder && !this.searchEverywhere) this.scheduleRefresh();
				void this.refreshCounts([e.folder]);
				break;
			case "counts":
				this.applyCounts(e.folders);
				break;
			case "snoozeWoke":
				if (this.folder === e.folder && !this.searchEverywhere) this.scheduleRefresh();
				void this.refreshCounts();
				toast.info(t("snooze.woke", { n: e.count }));
				break;
			case "connection":
				app.online = e.online;
				cache.serverDown = !e.online;
				if (e.online) this.refresh();
				break;
		}
	}

	private scheduleRefresh() {
		clearTimeout(this.refreshTimer);
		this.refreshTimer = setTimeout(() => void this.loadList(true), 400);
	}
}

export const mail = new MailState();

app.onAccountOpen(() => mail.start());
