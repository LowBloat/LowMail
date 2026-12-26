/**
 * The search box language, Gmail style:
 *
 *   from:ana to:bob cc:carla subject:"status report" body:invoice
 *   has:attachment is:unread|read|flagged|unflagged|answered|unanswered
 *   before:2026-01-31 after:01/01/2026 on:2026-02-14
 *   older_than:7d newer_than:2w (d, w, m, y)   larger:10k smaller:5M
 *   in:Projects in:all   label:Work   "exact phrase"   -negated   a OR b   (groups)
 *
 * Words next to each other must all match; OR binds tighter than that, so
 * `a OR b c` is `(a OR b) c`. Words without an operator are matched in the
 * scope picked in the filter panel. `in:` picks where to search and only
 * works at the top level. Unknown operators (`http://x`) are plain words.
 *
 * Pure functions, no Svelte: the parser builds the engine's `Query` tree,
 * the panel helpers keep the filter panel and the text in sync, and
 * `suggest` drives the autocomplete.
 */
import type { Query } from "./types";

export const OPERATORS = ["from", "to", "cc", "subject", "body", "has", "is", "in", "label", "before", "after", "on", "older_than", "newer_than", "larger", "smaller"] as const;
export type Operator = (typeof OPERATORS)[number];

export const IS_VALUES = ["unread", "read", "flagged", "unflagged", "answered", "unanswered"] as const;
const HAS_VALUES = ["attachment"] as const;

/** `noFolder` (an `in:` folder that does not exist) is found by the caller. */
export type QueryErrorCode = "missingValue" | "badDate" | "badAge" | "badSize" | "badIs" | "badHas" | "inPlacement" | "unbalanced" | "danglingOr" | "noFolder" | "noLabel";

export interface QueryError {
	code: QueryErrorCode;
	/** The text of the term at fault. */
	term: string;
}

export interface ParsedQuery {
	/** The engine's search tree; `null` when nothing is left to match. */
	query: Query | null;
	/** `in:<folder>` as typed (resolve with `resolveFolder`). */
	folder: string | null;
	/** `in:all`: search every folder. */
	everywhere: boolean;
	errors: QueryError[];
}

// ---- tokens ------------------------------------------------------------

export interface Token {
	type: "lparen" | "rparen" | "or" | "term";
	/** Span in the text, `-` included. */
	start: number;
	end: number;
	neg: boolean;
	/** A known operator (lower case), or `null` for words and phrases. */
	op: Operator | null;
	/** The word, the phrase or the operator's value, without quotes. */
	value: string;
	quoted: boolean;
}

const isSpace = (c: string) => /\s/.test(c);
const OPERATOR_SET = new Set<string>(OPERATORS);

function token(type: Token["type"], start: number, end: number, neg = false): Token {
	return { type, start, end, neg, op: null, value: "", quoted: false };
}

/** Reads a quoted string starting at the quote at `i`; an unterminated one runs to the end. */
function readQuoted(text: string, i: number): { value: string; end: number } {
	const close = text.indexOf('"', i + 1);
	return close < 0 ? { value: text.slice(i + 1), end: text.length } : { value: text.slice(i + 1, close), end: close + 1 };
}

export function tokenize(text: string): Token[] {
	const out: Token[] = [];
	const n = text.length;
	let i = 0;
	while (i < n) {
		const c = text[i];
		if (isSpace(c)) {
			i++;
			continue;
		}
		const start = i;
		if (c === "(" || c === ")") {
			out.push(token(c === "(" ? "lparen" : "rparen", start, i + 1));
			i++;
			continue;
		}
		let neg = false;
		if (c === "-" && i + 1 < n && !isSpace(text[i + 1]) && text[i + 1] !== ")") {
			if (text[i + 1] === "(") {
				out.push(token("lparen", start, i + 2, true));
				i += 2;
				continue;
			}
			neg = true;
			i++;
		}
		if (text[i] === '"') {
			const q = readQuoted(text, i);
			out.push({ ...token("term", start, q.end, neg), value: q.value, quoted: true });
			i = q.end;
			continue;
		}
		const op = /^([A-Za-z_]+):/.exec(text.slice(i));
		const name = op?.[1].toLowerCase();
		if (op && name && OPERATOR_SET.has(name)) {
			let j = i + op[0].length;
			if (text[j] === '"') {
				const q = readQuoted(text, j);
				out.push({ ...token("term", start, q.end, neg), op: name as Operator, value: q.value, quoted: true });
				i = q.end;
				continue;
			}
			const from = j;
			while (j < n && !isSpace(text[j]) && text[j] !== "(" && text[j] !== ")") j++;
			out.push({ ...token("term", start, j, neg), op: name as Operator, value: text.slice(from, j) });
			i = j;
			continue;
		}
		let j = i;
		while (j < n && !isSpace(text[j]) && text[j] !== "(" && text[j] !== ")") j++;
		const word = text.slice(i, j);
		if (word === "OR" && !neg) out.push(token("or", start, j));
		else out.push({ ...token("term", start, j, neg), value: word });
		i = j;
	}
	return out;
}

// ---- values ------------------------------------------------------------

const pad = (n: number) => String(n).padStart(2, "0");

/** A local calendar date as `YYYY-MM-DD`. */
export function isoDate(d: Date): string {
	return `${String(d.getFullYear()).padStart(4, "0")}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

/** `YYYY-MM-DD` (also with `/` or `.`) or `dd/mm/yyyy` (also `-` or `.`) to `YYYY-MM-DD`. */
export function parseDate(s: string): string | null {
	let y: number, m: number, d: number;
	const iso = /^(\d{4})[-/.](\d{1,2})[-/.](\d{1,2})$/.exec(s.trim());
	const br = /^(\d{1,2})[-/.](\d{1,2})[-/.](\d{4})$/.exec(s.trim());
	if (iso) [y, m, d] = [Number(iso[1]), Number(iso[2]), Number(iso[3])];
	else if (br) [d, m, y] = [Number(br[1]), Number(br[2]), Number(br[3])];
	else return null;
	if (y < 1 || m < 1 || m > 12 || d < 1) return null;
	const days = new Date(Date.UTC(2000, m, 0)).getUTCDate();
	const leap = m === 2 && d === 29 && ((y % 4 === 0 && y % 100 !== 0) || y % 400 === 0);
	if (d > days || (m === 2 && d === 29 && !leap)) return null;
	return `${String(y).padStart(4, "0")}-${pad(m)}-${pad(d)}`;
}

/** `7d`, `2w`, `3m`, `1y` back from `now`, as `YYYY-MM-DD`. */
export function ageDate(s: string, now: Date): string | null {
	const m = /^(\d{1,4})([dwmy])$/i.exec(s.trim());
	if (!m) return null;
	const n = Number(m[1]);
	const d = new Date(now.getFullYear(), now.getMonth(), now.getDate());
	switch (m[2].toLowerCase()) {
		case "d":
			d.setDate(d.getDate() - n);
			break;
		case "w":
			d.setDate(d.getDate() - 7 * n);
			break;
		case "m":
			d.setMonth(d.getMonth() - n);
			break;
		default:
			d.setFullYear(d.getFullYear() - n);
	}
	return d.getFullYear() >= 1 ? isoDate(d) : null;
}

/** `500`, `10k`, `1.5M`, `2G`, `10KB` to bytes (1k = 1024). */
export function parseSize(s: string): number | null {
	const m = /^(\d+(?:[.,]\d+)?)([kmg]?)b?$/i.exec(s.trim());
	if (!m) return null;
	const mult = { "": 1, k: 1024, m: 1024 ** 2, g: 1024 ** 3 }[m[2].toLowerCase() as "" | "k" | "m" | "g"];
	const bytes = Math.round(Number(m[1].replace(",", ".")) * mult);
	return Number.isFinite(bytes) ? bytes : null;
}

/** A value as it must be typed: quoted when it has spaces or parentheses. */
export function quoteValue(v: string): string {
	return /[\s()"]/.test(v) || v === "" ? `"${v.replace(/"/g, "")}"` : v;
}

// ---- parser ------------------------------------------------------------

function and(terms: Query[]): Query | null {
	const flat = terms.flatMap((t) => (t.kind === "and" ? t.terms : [t]));
	return flat.length === 0 ? null : flat.length === 1 ? flat[0] : { kind: "and", terms: flat };
}

function or(terms: Query[]): Query | null {
	const flat = terms.flatMap((t) => (t.kind === "or" ? t.terms : [t]));
	return flat.length === 0 ? null : flat.length === 1 ? flat[0] : { kind: "or", terms: flat };
}

interface Operand {
	q: Query | null;
	/** An `in:` term: the folder, or "all". */
	dir?: string;
	raw: string;
}

/** A label as `label:` names it: by name (any case), or by its keyword. */
export interface LabelLike {
	name: string;
	keyword: string;
}

/** The keyword of the label `value` names, or `null`. */
export function resolveLabel(value: string, labels: LabelLike[]): string | null {
	const v = value.toLowerCase();
	return labels.find((l) => l.name.toLowerCase() === v)?.keyword ?? labels.find((l) => l.keyword.toLowerCase() === v)?.keyword ?? null;
}

/** The search tree for `text`. `now` dates `older_than:`/`newer_than:`;
 * `labels` resolves `label:` (an unknown one is a `noLabel` mistake). */
export function parseQuery(text: string, now = new Date(), labels: LabelLike[] = []): ParsedQuery {
	const toks = tokenize(text);
	const errors: QueryError[] = [];
	const result: ParsedQuery = { query: null, folder: null, everywhere: false, errors };
	let pos = 0;
	const raw = (t: Token) => text.slice(t.start, t.end);

	function term(t: Token): Operand {
		const r = raw(t);
		const fail = (code: QueryErrorCode): Operand => (errors.push({ code, term: r }), { q: null, raw: r });
		const neg = (q: Query): Operand => ({ q: t.neg ? { kind: "not", term: q } : q, raw: r });
		const value = t.value.trim();
		if (!t.op) return value ? neg({ kind: "text", value }) : { q: null, raw: r };
		if (!value) return fail("missingValue");
		switch (t.op) {
			case "from":
			case "to":
			case "cc":
			case "subject":
			case "body":
				return neg({ kind: t.op, value });
			case "has":
				return /^attachments?$/i.test(value) ? neg({ kind: "hasAttachment" }) : fail("badHas");
			case "is": {
				const v = value.toLowerCase();
				return (IS_VALUES as readonly string[]).includes(v) ? neg({ kind: v as (typeof IS_VALUES)[number] }) : fail("badIs");
			}
			case "before":
			case "after":
			case "on": {
				const date = parseDate(value);
				return date ? neg({ kind: t.op, date }) : fail("badDate");
			}
			case "older_than":
			case "newer_than": {
				const date = ageDate(value, now);
				if (!date) return fail("badAge");
				return neg(t.op === "older_than" ? { kind: "before", date } : { kind: "after", date });
			}
			case "larger":
			case "smaller": {
				const bytes = parseSize(value);
				return bytes === null ? fail("badSize") : neg({ kind: t.op, bytes });
			}
			case "in":
				return t.neg ? fail("inPlacement") : { q: null, dir: value, raw: r };
			case "label": {
				const keyword = resolveLabel(value, labels);
				return keyword ? neg({ kind: "keyword", value: keyword }) : fail("noLabel");
			}
		}
	}

	function unary(): Operand {
		const t = toks[pos++];
		if (t.type !== "lparen") return term(t);
		const inner = sequence(true, false);
		if (toks[pos]?.type === "rparen") pos++;
		else errors.push({ code: "unbalanced", term: raw(t) });
		const q = and(inner);
		return { q: q && t.neg ? { kind: "not", term: q } : q, raw: text.slice(t.start, toks[pos - 1]?.end ?? text.length) };
	}

	function sequence(inGroup: boolean, top: boolean): Query[] {
		const items: Query[] = [];
		while (pos < toks.length) {
			const t = toks[pos];
			if (t.type === "rparen") {
				if (inGroup) return items;
				errors.push({ code: "unbalanced", term: ")" });
				pos++;
				continue;
			}
			if (t.type === "or") {
				errors.push({ code: "danglingOr", term: "OR" });
				pos++;
				continue;
			}
			const chain = [unary()];
			while (toks[pos]?.type === "or") {
				const next = toks[pos + 1];
				pos++;
				if (!next || next.type === "rparen" || next.type === "or") {
					errors.push({ code: "danglingOr", term: "OR" });
					break;
				}
				chain.push(unary());
			}
			for (const op of chain) {
				if (op.dir === undefined) continue;
				if (!top || chain.length > 1) {
					errors.push({ code: "inPlacement", term: op.raw });
				} else if (op.dir.toLowerCase() === "all") {
					result.everywhere = true;
					result.folder = null;
				} else {
					result.folder = op.dir;
					result.everywhere = false;
				}
			}
			const q = chain.length === 1 ? chain[0].q : or(chain.map((c) => c.q).filter((x): x is Query => x !== null));
			if (q) items.push(q);
		}
		return items;
	}

	result.query = and(sequence(false, true));
	return result;
}

// ---- folders -----------------------------------------------------------

export interface FolderLike {
	path: string;
	name: string;
	displayPath: string;
	role: string | null;
	/** The name the interface shows (localized for special folders). */
	label: string;
}

/** Without accents, as `fold` leaves them. */
const ROLE_WORDS: Record<string, string[]> = {
	inbox: ["inbox", "entrada", "caixa de entrada", "hop thu den"],
	sent: ["sent", "enviados", "enviadas", "da gui", "thu da gui"],
	drafts: ["drafts", "draft", "rascunhos", "thu nhap"],
	trash: ["trash", "lixeira", "deleted", "thung rac"],
	junk: ["junk", "spam", "lixo eletronico", "thu rac"],
	archive: ["archive", "arquivo", "arquivados", "luu tru"],
};

const fold = (s: string) =>
	s
		.normalize("NFD")
		.replace(/[̀-ͯ]/g, "")
		.toLowerCase()
		.replaceAll("đ", "d")
		.trim();

/** The path of the folder `in:<value>` names, if any. */
export function resolveFolder(value: string, folders: FolderLike[]): string | null {
	const exact = folders.find((f) => f.path === value || f.displayPath === value);
	if (exact) return exact.path;
	const v = fold(value);
	const role = Object.entries(ROLE_WORDS).find(([, words]) => words.includes(v))?.[0];
	const byRole = role && folders.find((f) => f.role === role);
	if (byRole) return byRole.path;
	for (const pick of [(f: FolderLike) => f.displayPath, (f: FolderLike) => f.path, (f: FolderLike) => f.label, (f: FolderLike) => f.name]) {
		const found = folders.find((f) => fold(pick(f)) === v);
		if (found) return found.path;
	}
	return null;
}

/** What to type after `in:` for a folder: its role for special folders, else its path. */
export function folderValue(f: Pick<FolderLike, "role" | "displayPath">): string {
	return quoteValue(f.role ?? f.displayPath);
}

// ---- filter panel ------------------------------------------------------

/** The filter panel: the operators it has controls for, and the rest of the text. */
export interface PanelState {
	/** Everything the controls below do not cover, as typed. */
	text: string;
	unread: boolean;
	flagged: boolean;
	answered: boolean;
	unanswered: boolean;
	attachment: boolean;
	/** `after:` (inclusive) and `before:` (exclusive), `YYYY-MM-DD`. */
	after: string | null;
	before: string | null;
	/** `in:all`. */
	everywhere: boolean;
}

interface Item {
	start: number;
	end: number;
	/** The only token when the item is a single term outside any OR. */
	single: Token | null;
}

/** Top-level items: single terms, groups, and OR chains, with their spans. */
function items(toks: Token[]): Item[] {
	const out: Item[] = [];
	let i = 0;
	const operandEnd = (k: number): number => {
		if (toks[k].type !== "lparen") return k + 1;
		let depth = 0;
		for (let j = k; j < toks.length; j++) {
			if (toks[j].type === "lparen") depth++;
			else if (toks[j].type === "rparen" && --depth === 0) return j + 1;
		}
		return toks.length;
	};
	while (i < toks.length) {
		const first = i;
		let next = operandEnd(i);
		while (toks[next]?.type === "or" && toks[next + 1] && toks[next + 1].type !== "rparen") next = operandEnd(next + 1);
		const single = next === first + 1 && toks[first].type === "term" ? toks[first] : null;
		out.push({ start: toks[first].start, end: toks[next - 1].end, single });
		i = next;
	}
	return out;
}

type PanelField = Exclude<keyof PanelState, "text" | "after" | "before">;

/** The panel control a single, non-negated term sets, if any. */
function panelField(t: Token): { field: PanelField } | { field: "after" | "before"; date: string } | null {
	if (t.neg || !t.op) return null;
	const v = t.value.trim().toLowerCase();
	if (t.op === "is" && (v === "unread" || v === "flagged" || v === "answered" || v === "unanswered")) return { field: v };
	if (t.op === "has" && /^attachments?$/.test(v)) return { field: "attachment" };
	if (t.op === "in" && v === "all") return { field: "everywhere" };
	if (t.op === "after" || t.op === "before") {
		const date = parseDate(v);
		return date ? { field: t.op, date } : null;
	}
	return null;
}

export function toPanel(text: string): PanelState {
	const state: PanelState = { text: "", unread: false, flagged: false, answered: false, unanswered: false, attachment: false, after: null, before: null, everywhere: false };
	const rest: string[] = [];
	for (const item of items(tokenize(text))) {
		const f = item.single && panelField(item.single);
		if (!f) rest.push(text.slice(item.start, item.end));
		// Several bounds of one kind: all apply, so the tightest one is kept
		// (dates are YYYY-MM-DD and compare as text).
		else if (f.field === "after") state.after = state.after && state.after > f.date ? state.after : f.date;
		else if (f.field === "before") state.before = state.before && state.before < f.date ? state.before : f.date;
		else state[f.field] = true;
	}
	state.text = rest.join(" ");
	return state;
}

export function fromPanel(p: PanelState): string {
	let rest = p.text.trim();
	if (p.everywhere) {
		// `in:all` replaces any other folder.
		rest = items(tokenize(rest))
			.filter((it) => it.single?.op !== "in" || it.single.neg)
			.map((it) => rest.slice(it.start, it.end))
			.join(" ");
	}
	const parts = [rest];
	if (p.unread) parts.push("is:unread");
	if (p.flagged) parts.push("is:flagged");
	if (p.answered) parts.push("is:answered");
	if (p.unanswered) parts.push("is:unanswered");
	if (p.attachment) parts.push("has:attachment");
	if (p.after) parts.push(`after:${p.after}`);
	if (p.before) parts.push(`before:${p.before}`);
	if (p.everywhere) parts.push("in:all");
	return parts.filter(Boolean).join(" ");
}

/** `text` with one panel control changed. */
export function withPanel(text: string, change: Partial<PanelState>): string {
	return fromPanel({ ...toPanel(text), ...change });
}

// ---- suggestions -------------------------------------------------------

export interface Suggestion {
	/** Replaces the word at the caret. */
	insert: string;
	/** What the list shows. */
	label: string;
	/** An i18n key describing it ("" for none). */
	hint: string;
	/** An operator still waiting for its value: keep suggesting after inserting it. */
	more: boolean;
}

export interface SuggestContext {
	/** Folders for `in:`: what to type and what to show. */
	folders: { value: string; label: string }[];
	/** Label names for `label:`. */
	labels?: string[];
	now?: Date;
	/** Show every operator for an empty word (asked with ArrowDown or Ctrl+Space). */
	explicit?: boolean;
}

export interface SuggestResult {
	/** Span of the text the chosen suggestion replaces. */
	from: number;
	to: number;
	items: Suggestion[];
	/** For `from:`/`to:`/`cc:`: the partial address to look up in the contacts. */
	contacts: { op: "from" | "to" | "cc"; query: string } | null;
}

export const OPERATOR_HINTS: Record<Operator, string> = {
	from: "searchOps.op.from",
	to: "searchOps.op.to",
	cc: "searchOps.op.cc",
	subject: "searchOps.op.subject",
	body: "searchOps.op.body",
	has: "searchOps.op.has",
	is: "searchOps.op.is",
	in: "searchOps.op.in",
	label: "searchOps.op.label",
	before: "searchOps.op.before",
	after: "searchOps.op.after",
	on: "searchOps.op.on",
	older_than: "searchOps.op.olderThan",
	newer_than: "searchOps.op.newerThan",
	larger: "searchOps.op.larger",
	smaller: "searchOps.op.smaller",
};

export const VALUE_HINTS: Record<string, string> = {
	"is:unread": "searchOps.is.unread",
	"is:read": "searchOps.is.read",
	"is:flagged": "searchOps.is.flagged",
	"is:unflagged": "searchOps.is.unflagged",
	"is:answered": "searchOps.is.answered",
	"is:unanswered": "searchOps.is.unanswered",
	"has:attachment": "searchOps.has.attachment",
	"in:all": "searchOps.in.all",
	"age:1d": "searchOps.age.1d",
	"age:7d": "searchOps.age.7d",
	"age:2w": "searchOps.age.2w",
	"age:1m": "searchOps.age.1m",
	"age:6m": "searchOps.age.6m",
	"age:1y": "searchOps.age.1y",
	"date:today": "searchOps.date.today",
	"date:week": "searchOps.date.weekAgo",
	"date:month": "searchOps.date.monthAgo",
	"date:year": "searchOps.date.yearStart",
};

const EMPTY: SuggestResult = { from: 0, to: 0, items: [], contacts: null };

/** Suggestions for the word at `caret`. */
export function suggest(text: string, caret: number, ctx: SuggestContext): SuggestResult {
	const t = tokenize(text).find((x) => x.type === "term" && x.start < caret && caret <= x.end);
	const prev = text[caret - 1];
	if (!t && caret > 0 && prev !== undefined && !isSpace(prev) && prev !== "(") return { ...EMPTY, from: caret, to: caret };
	const from = t ? t.start + (t.neg ? 1 : 0) : caret;
	const to = t ? t.end : caret;
	const base = { from, to, contacts: null };
	if (t?.quoted && !t.op) return { ...base, items: [] };

	if (!t?.op) {
		const word = (t?.value ?? "").toLowerCase();
		if (!word && !ctx.explicit) return { ...base, items: [] };
		const items = OPERATORS.filter((o) => o.startsWith(word)).map((o) => ({ insert: `${o}:`, label: `${o}:`, hint: OPERATOR_HINTS[o], more: true }));
		return { ...base, items };
	}

	const op = t.op;
	const partial = t.value.toLowerCase();
	const now = ctx.now ?? new Date();
	const pick = (values: { value: string; label?: string; hint: string }[]) =>
		values
			.filter((v) => v.value.toLowerCase().startsWith(partial.replace(/^"/, "")) && v.value.toLowerCase() !== partial)
			.map((v) => ({ insert: `${op}:${v.value} `, label: `${op}:${v.label ?? v.value}`, hint: v.hint, more: false }));

	switch (op) {
		case "is":
			return { ...base, items: pick(IS_VALUES.map((v) => ({ value: v, hint: VALUE_HINTS[`is:${v}`] }))) };
		case "has":
			return { ...base, items: pick(HAS_VALUES.map((v) => ({ value: v, hint: VALUE_HINTS[`has:${v}`] }))) };
		case "in": {
			const values: { value: string; label?: string; hint: string }[] = [{ value: "all", hint: VALUE_HINTS["in:all"] }, ...ctx.folders.map((f) => ({ value: f.value, label: f.label, hint: "" }))];
			const p = partial.replace(/^"/, "");
			const items = values
				.filter((v) => (v.value.toLowerCase().replace(/^"/, "").startsWith(p) || v.label?.toLowerCase().startsWith(p)) && v.value.toLowerCase() !== partial)
				.map((v) => ({ insert: `in:${v.value} `, label: v.label ?? `in:${v.value}`, hint: v.hint, more: false }));
			return { ...base, items };
		}
		case "label": {
			const p = partial.replace(/^"/, "");
			const items = (ctx.labels ?? [])
				.filter((name) => name.toLowerCase().startsWith(p) && quoteValue(name).toLowerCase() !== partial)
				.map((name) => ({ insert: `label:${quoteValue(name)} `, label: `label:${name}`, hint: "", more: false }));
			return { ...base, items };
		}
		case "before":
		case "after":
		case "on": {
			const day = (back: number) => isoDate(new Date(now.getFullYear(), now.getMonth(), now.getDate() - back));
			return {
				...base,
				items: pick([
					{ value: day(0), hint: VALUE_HINTS["date:today"] },
					{ value: day(7), hint: VALUE_HINTS["date:week"] },
					{ value: day(30), hint: VALUE_HINTS["date:month"] },
					{ value: `${now.getFullYear()}-01-01`, hint: VALUE_HINTS["date:year"] },
				]),
			};
		}
		case "older_than":
		case "newer_than":
			return { ...base, items: pick(["1d", "7d", "2w", "1m", "6m", "1y"].map((v) => ({ value: v, hint: VALUE_HINTS[`age:${v}`] }))) };
		case "larger":
		case "smaller":
			return { ...base, items: pick(["100k", "1M", "5M", "10M"].map((v) => ({ value: v, hint: "" }))) };
		case "from":
		case "to":
		case "cc":
			return { ...base, items: [], contacts: partial.length >= 2 ? { op, query: t.value } : null };
		default:
			return { ...base, items: [] };
	}
}

/** `text` with the suggestion put in place of `from..to`, and the caret after it. */
export function applySuggestion(text: string, s: SuggestResult, item: Suggestion): { text: string; caret: number } {
	const after = text.slice(s.to);
	let insert = item.insert;
	let skip = 0;
	// No double space when a space already follows: the caret goes past it.
	if (insert.endsWith(" ") && /^\s/.test(after)) {
		insert = insert.slice(0, -1);
		skip = 1;
	}
	return { text: text.slice(0, s.from) + insert + after, caret: s.from + insert.length + skip };
}
