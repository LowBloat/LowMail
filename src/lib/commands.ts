/**
 * The command registry behind the command palette (Ctrl+K). Features register
 * commands (or providers that build commands from state, like one per folder)
 * and the palette lists the ones available right now, ranked by a fuzzy match
 * on the typed text, with recently used commands first.
 *
 * This module holds no application state, so it can be tested on its own:
 * commands call the action functions of the state modules in `run`, and say
 * when they apply with `when` and `shell`.
 */
import type { Component } from "svelte";

export type Shell = "web" | "desktop";

export interface Command {
	/** Stable and unique: recent commands are remembered by id. */
	id: string;
	/** Group id (see `defineGroup`); the palette shows a heading per group. */
	group: string;
	/** Shown and matched. A function so it follows the interface language. */
	label: string | (() => string);
	/** Other words that find the command ("dark", "tema"…). */
	keywords?: string[] | (() => string[]);
	/** Keyboard shortcut in the "Ctrl+K" notation, shown next to the label. */
	hint?: string;
	/** A number shown after the label (unread messages of a folder). */
	badge?: number | (() => number | undefined);
	icon?: Component<{ size?: number | string; class?: string }>;
	/** Only in this shell; both when unset. */
	shell?: Shell;
	/** Available in the current context; always when unset. */
	when?: () => boolean;
	/** Listed only when the typed text matches it, never in the full list (one
	 * "move to" command per folder, for example). */
	searchOnly?: boolean;
	run: () => unknown;
}

export interface Group {
	id: string;
	label: () => string;
	/** Lower comes first. */
	order: number;
}

export type Provider = () => Command[];

export const read = <T>(value: T | (() => T)): T => (typeof value === "function" ? (value as () => T)() : value);
export class CommandRegistry {
	private commands = new Map<string, Command>();
	private providers = new Map<string, Provider>();
	private groups = new Map<string, Group>();

	/** Adds commands (replacing any with the same id); returns a function that removes them. */
	register(list: Command | Command[]): () => void {
		const items = Array.isArray(list) ? list : [list];
		for (const c of items) this.commands.set(c.id, c);
		return () => {
			for (const c of items) if (this.commands.get(c.id) === c) this.commands.delete(c.id);
		};
	}

	/** Adds a function that builds commands from the current state each time the palette lists them. */
	registerProvider(id: string, provider: Provider): () => void {
		this.providers.set(id, provider);
		return () => {
			if (this.providers.get(id) === provider) this.providers.delete(id);
		};
	}

	defineGroup(group: Group): void {
		this.groups.set(group.id, group);
	}

	group(id: string): Group | undefined {
		return this.groups.get(id);
	}

	/** Every command, registered or provided, unique by id (registered ones win). */
	all(): Command[] {
		const out = new Map(this.commands);
		for (const provider of this.providers.values()) {
			let list: Command[] = [];
			try {
				list = provider();
			} catch {
				// A provider that fails offers nothing this time.
			}
			for (const c of list) if (!out.has(c.id)) out.set(c.id, c);
		}
		return [...out.values()];
	}

	/** The commands that apply in this shell and context. */
	available(shell: Shell): Command[] {
		return this.all().filter((c) => isAvailable(c, shell));
	}

	/** Group order, then registration order inside a group. */
	sortByGroup(list: Command[]): Command[] {
		const order = (c: Command) => this.groups.get(c.group)?.order ?? Number.MAX_SAFE_INTEGER;
		return list
			.map((c, i) => ({ c, i }))
			.sort((a, b) => order(a.c) - order(b.c) || a.i - b.i)
			.map((x) => x.c);
	}
}

export function isAvailable(c: Command, shell: Shell): boolean {
	if (c.shell && c.shell !== shell) return false;
	if (!c.when) return true;
	try {
		return c.when();
	} catch {
		return false;
	}
}

// ---- fuzzy matching -------------------------------------------------------

/** Lower case without accents, so "acao" finds "Ação". The Vietnamese đ is a letter of its own, not an accented d. */
export function normalize(text: string): string {
	return text.normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase().replaceAll("đ", "d");
}

const BOUNDARY = /[\s/\\._\-:›>()[\]]/;

function atBoundary(text: string, i: number): boolean {
	return i === 0 || BOUNDARY.test(text[i - 1]);
}

/** Whether the letters of `q` from `k` on appear in order in `s` from `from` on (spaces skipped). */
function inOrder(q: string, k: number, s: string, from: number): boolean {
	let at = from;
	for (let j = k; j < q.length; j++) {
		if (q[j] === " ") continue;
		at = s.indexOf(q[j], at);
		if (at < 0) return false;
		at++;
	}
	return true;
}

/**
 * How well `query` matches `text`, or `null` when it does not. Higher is
 * better, in tiers: the text starting with the query, then the query at the
 * start of a word, then anywhere, then its letters in order (initials and
 * consecutive letters count more, gaps less). Both are normalized first.
 */
export function fuzzyScore(query: string, text: string): number | null {
	const q = normalize(query).trim();
	const s = normalize(text);
	if (!q) return 0;
	if (!s) return null;
	if (s.startsWith(q)) return 4000 - Math.min(s.length - q.length, 999);
	const at = s.indexOf(q);
	if (at > 0) {
		// Prefer a later occurrence at the start of a word over an earlier one inside one.
		for (let i = at; i >= 0; i = s.indexOf(q, i + 1)) if (atBoundary(s, i)) return 3000 - Math.min(i, 999);
		return 2000 - Math.min(at, 999);
	}
	if (!inOrder(q, 0, s, 0)) return null;
	let score = 0;
	let from = 0;
	let previous = -2;
	for (let k = 0; k < q.length; k++) {
		const ch = q[k];
		if (ch === " ") continue;
		// The earliest occurrence always leaves the rest of the query matchable.
		let found = s.indexOf(ch, from);
		// A later match at the start of a word reads better than an earlier one inside one,
		// unless the earlier one continues the previous match, or the rest of the query
		// only fits between the two ("msgs" in "Mensagens / Spam").
		if (found !== previous + 1 && !atBoundary(s, found)) {
			for (let i = s.indexOf(ch, found + 1); i >= 0; i = s.indexOf(ch, i + 1)) {
				if (atBoundary(s, i) && inOrder(q, k + 1, s, i + 1)) {
					found = i;
					break;
				}
			}
		}
		score += 10;
		if (found === previous + 1) score += 25;
		else if (atBoundary(s, found)) score += 20;
		else score -= Math.min(found - from, 10);
		previous = found;
		from = found + 1;
	}
	return Math.max(1, Math.min(1999, score));
}

/**
 * Score of a command for a query: every word of the query must match the
 * label or a keyword (the label counts more); the whole query inside the
 * label adds a bonus. `null` when a word matches nothing.
 */
export function matchScore(query: string, label: string, keywords: string[] = []): number | null {
	const words = normalize(query).trim().split(/\s+/).filter(Boolean);
	if (!words.length) return 0;
	let total = 0;
	for (const word of words) {
		let best: number | null = null;
		const own = fuzzyScore(word, label);
		if (own !== null) best = own;
		for (const k of keywords) {
			const s = fuzzyScore(word, k);
			if (s !== null && (best === null || s * 0.8 > best)) best = s * 0.8;
		}
		if (best === null) return null;
		total += best;
	}
	if (words.length > 1) {
		const whole = fuzzyScore(words.join(" "), label);
		if (whole !== null && whole >= 2000) total += 1000;
	}
	return total;
}

// ---- recent commands ------------------------------------------------------

export const RECENT_LIMIT = 8;

/** Most recent first, without repeats, at most `RECENT_LIMIT`. */
export function pushRecent(recent: string[], id: string): string[] {
	return [id, ...recent.filter((x) => x !== id)].slice(0, RECENT_LIMIT);
}

/** Extra score for recently used commands: more for the latest one. */
export function recentBonus(recent: string[], id: string): number {
	const i = recent.indexOf(id);
	return i < 0 ? 0 : (RECENT_LIMIT - i) * 60;
}

export interface StorageLike {
	getItem(key: string): string | null;
	setItem(key: string, value: string): void;
}

/** Recent commands kept in the browser (per device), never failing when storage is blocked. */
export function loadRecent(storage: StorageLike | undefined, key: string): string[] {
	try {
		const value = JSON.parse(storage?.getItem(key) ?? "[]");
		return Array.isArray(value) ? value.filter((x): x is string => typeof x === "string").slice(0, RECENT_LIMIT) : [];
	} catch {
		return [];
	}
}

export function saveRecent(storage: StorageLike | undefined, key: string, recent: string[]): void {
	try {
		storage?.setItem(key, JSON.stringify(recent));
	} catch {
		// Private windows and blocked storage: recent commands last until the reload.
	}
}

// ---- listing --------------------------------------------------------------

export interface Section {
	/** A group id, `"recent"` or `"results"`. */
	id: string;
	commands: Command[];
}

export const RECENT_SHOWN = 5;

/**
 * The palette's list. Without a query: the recent commands, then every group
 * (search-only commands left out). With one: a single section of matches,
 * best first, recent commands lifted a little.
 */
export function rank(registry: CommandRegistry, available: Command[], query: string, recent: string[]): Section[] {
	if (!query.trim()) {
		const byId = new Map(available.map((c) => [c.id, c]));
		const recents = recent
			.map((id) => byId.get(id))
			.filter((c): c is Command => !!c && !c.searchOnly)
			.slice(0, RECENT_SHOWN);
		const shown = new Set(recents.map((c) => c.id));
		const sections: Section[] = recents.length ? [{ id: "recent", commands: recents }] : [];
		for (const c of registry.sortByGroup(available.filter((c) => !c.searchOnly && !shown.has(c.id)))) {
			const last = sections[sections.length - 1];
			if (last && last.id === c.group) last.commands.push(c);
			else sections.push({ id: c.group, commands: [c] });
		}
		return sections;
	}
	const scored: { c: Command; score: number; i: number }[] = [];
	available.forEach((c, i) => {
		const score = matchScore(query, read(c.label), c.keywords ? read(c.keywords) : []);
		if (score !== null) scored.push({ c, score: score + recentBonus(recent, c.id) - (c.searchOnly ? 100 : 0), i });
	});
	scored.sort((a, b) => b.score - a.score || a.i - b.i);
	return scored.length ? [{ id: "results", commands: scored.map((x) => x.c) }] : [];
}

/** The application's registry: the palette lists it, features register into it. */
export const registry = new CommandRegistry();
