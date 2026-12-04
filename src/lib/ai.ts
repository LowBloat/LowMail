/**
 * The AI assistant's pure helpers (no Svelte): the types of its engine
 * methods (`ai.*`, crates/lowmail-core/src/ai), and what the interface does
 * with the model's text. Model output is untrusted: it is never rendered as
 * HTML, only split into blocks of text (bullets, a few headings, **bold**)
 * shown with text nodes, and turned into editor paragraphs as plain text.
 */

export type AiProvider = "anthropic" | "openai" | "server";
export type RewriteStyle = "shorter" | "formal" | "friendly" | "grammar";

/** `ai.get` / `ai.save`: never the key, only whether one is saved. */
export interface AiView {
	available: boolean;
	enabled: boolean;
	provider: AiProvider;
	model: string;
	baseUrl: string;
	keySaved: boolean;
	/** The provider the web server's admin offers, if any. */
	server: { provider: "anthropic" | "openai"; model: string } | null;
	/** Private addresses and plain http may be used (desktop). */
	allowPrivate: boolean;
	defaultModel: string;
}

export type AiTask =
	| { task: "summarize"; folder: string; uid: number; thread: boolean; language: string }
	| { task: "draft"; source: { folder: string; uid: number } | null; instruction: string; draft: string; subject: string }
	| { task: "rewrite"; text: string; style: RewriteStyle }
	| { task: "search"; request: string; today: string; folders: string[]; labels: string[] };

export interface AiPoll {
	text: string;
	next: number;
	done: boolean;
	error?: { kind: string; message: string; detail?: string };
	/** The answer stopped at a length limit. */
	cut: boolean;
	/** Part of the mail was left out because it was too long. */
	inputCut: boolean;
}

// ---- showing an answer -----------------------------------------------------

export interface Span {
	text: string;
	bold: boolean;
}

export type Block = { kind: "bullet"; spans: Span[] } | { kind: "heading"; spans: Span[] } | { kind: "text"; spans: Span[] };

/** `**bold**` runs; an unclosed `**` is kept as it is. */
export function spans(line: string): Span[] {
	const out: Span[] = [];
	let rest = line;
	while (rest) {
		const open = rest.indexOf("**");
		const close = open >= 0 ? rest.indexOf("**", open + 2) : -1;
		if (open < 0 || close < 0) {
			out.push({ text: rest, bold: false });
			break;
		}
		if (open > 0) out.push({ text: rest.slice(0, open), bold: false });
		if (close > open + 2) out.push({ text: rest.slice(open + 2, close), bold: true });
		rest = rest.slice(close + 2);
	}
	return out;
}

/** The model's text as blocks: `- `/`* `/`• `/`1. ` lines are bullets,
 * `#` lines and short lines ending in `:` are headings, the rest text. */
export function blocks(text: string): Block[] {
	const out: Block[] = [];
	for (const raw of text.split(/\r?\n/)) {
		const line = raw.trim();
		if (!line) continue;
		const bullet = /^(?:[-*•]|\d{1,2}[.)])\s+(.*)$/.exec(line);
		if (bullet) {
			out.push({ kind: "bullet", spans: spans(bullet[1]) });
			continue;
		}
		const heading = /^#{1,6}\s+(.*)$/.exec(line);
		if (heading) out.push({ kind: "heading", spans: spans(heading[1].replace(/\*\*/g, "")) });
		else if (line.length <= 60 && /:\**$/.test(line)) out.push({ kind: "heading", spans: spans(line.replace(/\*\*/g, "")) });
		else out.push({ kind: "text", spans: spans(line) });
	}
	return out;
}

/** Plain text of an answer for the editor: markdown emphasis and stray
 * code fences dropped, line ends normalized, no blank lines at the ends. */
export function plainAnswer(text: string): string {
	return text
		.replace(/\r\n?/g, "\n")
		.replace(/^```[a-z]*\n?|\n?```$/g, "")
		.replace(/\*\*(.+?)\*\*/g, "$1")
		.replace(/\n{3,}/g, "\n\n")
		.trim();
}

/** The search query in an answer: its first line with text, without the
 * backticks, quotes or "Query:" a model may wrap it in. */
export function searchFromAnswer(text: string): string {
	const line =
		plainAnswer(text)
			.split("\n")
			.map((l) => l.trim())
			.find((l) => l.length > 0) ?? "";
	let q = line.replace(/^(?:query|consulta|busca|search)\s*:\s*/i, "").trim();
	if (q.length > 1 && q.startsWith("`") && q.endsWith("`")) q = q.slice(1, -1).trim();
	// Single quotes around the whole query (double quotes are a phrase search).
	if (/^'[^']*'$/.test(q)) q = q.slice(1, -1).trim();
	return q.slice(0, 1000);
}

/** Today in the user's time zone, `YYYY-MM-DD`, for relative dates. */
export function today(now = new Date()): string {
	const p = (n: number) => String(n).padStart(2, "0");
	return `${now.getFullYear()}-${p(now.getMonth() + 1)}-${p(now.getDate())}`;
}

/** What the user wrote in a plain-text draft, for the draft request's
 * context: the signature and the quoted original left out (the engine reads
 * the original itself). */
export function ownPlainText(text: string): string {
	const lines = text.replace(/\r\n?/g, "\n").split("\n");
	const out: string[] = [];
	for (const line of lines) {
		if (line === "-- ") break;
		if (line.startsWith(">")) continue;
		out.push(line);
	}
	return out.join("\n").trim();
}

/** Inserts `insert` into `text` in place of `from`..`to` (a text area's selection). */
export function splice(text: string, from: number, to: number, insert: string): string {
	const a = Math.max(0, Math.min(from, text.length));
	const b = Math.max(a, Math.min(to, text.length));
	return text.slice(0, a) + insert + text.slice(b);
}
