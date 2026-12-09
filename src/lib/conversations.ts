/**
 * The message list grouped by conversation (the engine groups, see
 * crates/lowmail-core/src/threads.rs): what a conversation's row shows and
 * which rows and messages a list of conversations stands for. No state here,
 * so it can be tested on its own.
 */
import type { Address, Flags, MessageSummary } from "./types";

/** A conversation's row: its latest message, with what all of them share. */
export interface ConversationRow extends MessageSummary {
	/** Messages of the conversation in the list. */
	count: number;
	/** Senders (or recipients, in Sent and Drafts), oldest first, each once. */
	people: Address[];
}

/**
 * The row of a conversation from its loaded messages: the latest message's
 * date, the first message's subject, unread when any is, flagged, answered,
 * with files or labels when any message is. `count` is every message of the
 * conversation, loaded or not.
 */
export function aggregate(members: MessageSummary[], count: number, recipients = false): ConversationRow | undefined {
	if (!members.length) return undefined;
	const byDate = [...members].sort((a, b) => a.date - b.date);
	const first = byDate[0];
	const latest = byDate[byDate.length - 1];
	const any = (f: (m: MessageSummary) => boolean) => members.some(f);
	const keywords: string[] = [];
	for (const m of byDate) for (const k of m.flags.keywords ?? []) if (!keywords.some((x) => x.toLowerCase() === k.toLowerCase())) keywords.push(k);
	const flags: Flags = {
		...latest.flags,
		seen: members.every((m) => m.flags.seen),
		answered: any((m) => m.flags.answered),
		flagged: any((m) => m.flags.flagged),
		forwarded: any((m) => m.flags.forwarded),
		draft: any((m) => m.flags.draft),
		junk: any((m) => m.flags.junk),
		keywords,
	};
	return {
		...latest,
		subject: first.subject || latest.subject,
		flags,
		hasAttachments: any((m) => m.hasAttachments),
		priority: any((m) => m.priority === "high") ? "high" : latest.priority,
		size: members.reduce((s, m) => s + m.size, 0),
		count,
		people: people(byDate, recipients),
	};
}

/** Each address once, in the order the messages came (sorted oldest first). */
function people(byDate: MessageSummary[], recipients: boolean): Address[] {
	const out: Address[] = [];
	const seen = new Set<string>();
	for (const m of byDate) {
		for (const a of recipients ? [...m.to, ...m.cc] : m.from.slice(0, 1)) {
			const key = a.email.toLowerCase();
			if (!seen.has(key)) {
				seen.add(key);
				out.push(a);
			}
		}
	}
	return out;
}

/** "Ana" for "Ana Souza <ana@x>", "ana" for a bare address. */
export function shortName(a: Address): string {
	const name = a.name?.trim().replace(/^["']|["']$/g, "");
	if (name) return name.split(/[\s,]+/)[0];
	return a.email.split("@")[0];
}

/**
 * "Ana, me, Bruno" for a conversation's row: short names, "me" for the
 * account's own addresses, at most three (the first and the last two).
 */
export function peopleLabel(list: Address[], isMine: (email: string) => boolean, me: string): string {
	const names: string[] = [];
	for (const a of list) {
		const n = isMine(a.email) ? me : shortName(a);
		if (!names.includes(n)) names.push(n);
	}
	if (names.length <= 3) return names.join(", ");
	return `${names[0]} … ${names.slice(-2).join(", ")}`;
}

/** The message a conversation opens on: its oldest unread one, else its latest. */
export function messageToOpen(members: MessageSummary[]): MessageSummary | undefined {
	const byDate = [...members].sort((a, b) => a.date - b.date);
	return byDate.find((m) => !m.flags.seen) ?? byDate[byDate.length - 1];
}

/**
 * A conversation for the reading pane from several sources (the engine's
 * `messages.thread`, the grouped list): each message once (by folder and UID,
 * and by Message-ID, as a copy may sit in two folders), oldest first.
 */
export function joinConversation(...lists: MessageSummary[][]): MessageSummary[] {
	const out: MessageSummary[] = [];
	const keys = new Set<string>();
	const ids = new Set<string>();
	for (const list of lists) {
		for (const m of list) {
			const key = `${m.folder}\u0000${m.uid}`;
			if (keys.has(key) || (m.messageId && ids.has(m.messageId))) continue;
			keys.add(key);
			if (m.messageId) ids.add(m.messageId);
			out.push(m);
		}
	}
	return out.sort((a, b) => a.date - b.date);
}

/**
 * Rows of the list: one per conversation (its first message's key), followed
 * by its other messages when it is expanded.
 */
export function rowKeys<K>(groups: K[][], expanded: ReadonlySet<K>): K[] {
	const out: K[] = [];
	for (const g of groups) {
		if (!g.length) continue;
		out.push(g[0]);
		if (g.length > 1 && expanded.has(g[0])) for (let i = 1; i < g.length; i++) out.push(g[i]);
	}
	return out;
}

/**
 * The messages that rows stand for: a collapsed conversation's row is all of
 * its messages, any other row its own message. Each message once, in order.
 */
export function messagesOf<K>(rows: K[], conversations: ReadonlyMap<K, K[]>, expanded: ReadonlySet<K>): K[] {
	if (!conversations.size) return rows;
	const out: K[] = [];
	const seen = new Set<K>();
	for (const row of rows) {
		const list = expanded.has(row) ? [row] : (conversations.get(row) ?? [row]);
		for (const k of list) {
			if (!seen.has(k)) {
				seen.add(k);
				out.push(k);
			}
		}
	}
	return out;
}

/**
 * Conversations without the messages in `gone`. A conversation whose first
 * message went keeps going under its next one (`renamed`: old row → new row).
 */
export function withoutMessages<K>(groups: K[][], gone: ReadonlySet<K>): { groups: K[][]; renamed: Map<K, K> } {
	const out: K[][] = [];
	const renamed = new Map<K, K>();
	for (const g of groups) {
		const left = g.filter((k) => !gone.has(k));
		if (!left.length) continue;
		if (left[0] !== g[0]) renamed.set(g[0], left[0]);
		out.push(left);
	}
	return { groups: out, renamed };
}
