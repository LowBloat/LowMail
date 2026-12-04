/**
 * unified-followup: the lists of every account on the desktop ("All
 * inboxes", "All flagged"). Rows carry their account in the key, so every
 * action goes to the message's own account; each account's list arrives
 * newest first and the lists are merged by date, page by page. Pure
 * functions, tested in unified.test.ts.
 */
import { LABEL_COLORS, type LabelColor, type MessageSummary } from "./types";

/** Separates the account from the folder in the key of a row of another account. */
export const ACCOUNT_MARK = "\u0001";

/** The row key of a message (`account`: the lists of every account). */
export function rowKey(folder: string, uid: number, account?: string | null): string {
	return `${account ? account + ACCOUNT_MARK : ""}${folder}\u0000${uid}`;
}

/** The parts of a row key; `account` only for keys that carry one. */
export function splitKey(key: string): { folder: string; uid: number; account?: string } {
	const i = key.lastIndexOf("\u0000");
	const head = key.slice(0, i);
	const uid = Number(key.slice(i + 1));
	const mark = head.indexOf(ACCOUNT_MARK);
	if (mark < 0) return { folder: head, uid };
	return { account: head.slice(0, mark), folder: head.slice(mark + 1), uid };
}

/** One account's part of a merged list. */
export interface Stream {
	account: string;
	/** Every UID of the list, in its order (newest first). */
	uids: number[];
	/** Summaries loaded so far, in list order (messages gone meanwhile are missing). */
	items: MessageSummary[];
	/** How many of `uids` were asked for. */
	asked: number;
}

/** UIDs remain to be loaded. */
export const hasMore = (s: Stream) => s.asked < s.uids.length;

/** The next UIDs of `s` to load, at most `size`. */
export function nextPage(s: Stream, size: number): number[] {
	return s.uids.slice(s.asked, s.asked + size);
}

export interface Merged {
	/** Messages in date order (newest first), with their account. */
	rows: { account: string; item: MessageSummary }[];
	/** Accounts whose next page must load before the list can go on. */
	blocked: string[];
}

/**
 * Merges the loaded messages of every account, newest first. The list goes
 * only as far as it is known to be complete: once an account with more
 * messages on the server has none loaded left, an older message of another
 * account could come after one of its unloaded ones, so it stops there and
 * names that account in `blocked`.
 */
export function merge(streams: Stream[]): Merged {
	const at = streams.map(() => 0);
	const rows: Merged["rows"] = [];
	for (;;) {
		const blocked = streams.filter((s, i) => at[i] >= s.items.length && hasMore(s)).map((s) => s.account);
		if (blocked.length) return { rows, blocked };
		let pick = -1;
		for (let i = 0; i < streams.length; i++) {
			if (at[i] >= streams[i].items.length) continue;
			if (pick < 0 || streams[i].items[at[i]].date > streams[pick].items[at[pick]].date) pick = i;
		}
		if (pick < 0) return { rows, blocked: [] };
		rows.push({ account: streams[pick].account, item: streams[pick].items[at[pick]] });
		at[pick]++;
	}
}

/** Messages in every list, for the count of the list's title. */
export function totalOf(streams: Stream[]): number {
	return streams.reduce((n, s) => n + s.uids.length, 0);
}

/** The colour of an account's chip: its place among the accounts. */
export function accountColor(ids: string[], id: string): LabelColor {
	const i = ids.indexOf(id);
	// Slate (the first) is the default label colour: accounts start one later.
	return LABEL_COLORS[((i < 0 ? 0 : i) + 1) % LABEL_COLORS.length];
}

/** The sum of the unread counts of every account. */
export function unreadTotal(counts: Map<string, number>): number {
	let n = 0;
	for (const v of counts.values()) n += Math.max(0, v);
	return n;
}
