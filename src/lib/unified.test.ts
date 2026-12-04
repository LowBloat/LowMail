import { describe, expect, test } from "bun:test";
import { accountColor, hasMore, merge, nextPage, rowKey, splitKey, totalOf, unreadTotal, type Stream } from "./unified";
import type { MessageSummary } from "./types";

const msg = (uid: number, date: number, folder = "INBOX"): MessageSummary =>
	({ uid, folder, date, subject: `m${uid}`, from: [], to: [], cc: [], flags: { seen: false, flagged: false, answered: false, draft: false, deleted: false, forwarded: false }, size: 1 }) as unknown as MessageSummary;

/** A stream whose first `loaded` messages are loaded; dates fall with the UID order given. */
function stream(account: string, dated: [number, number][], loaded: number): Stream {
	return { account, uids: dated.map(([uid]) => uid), items: dated.slice(0, loaded).map(([uid, date]) => msg(uid, date)), asked: loaded };
}

describe("row keys", () => {
	test("a key without an account is the folder's", () => {
		expect(rowKey("INBOX", 7)).toBe("INBOX\u00007");
		expect(splitKey("INBOX\u00007")).toEqual({ folder: "INBOX", uid: 7 });
	});

	test("the account comes back out of the key, folder and uid intact", () => {
		const key = rowKey("Pasta/Sub pasta", 42, "ana@exemplo.com.br");
		expect(splitKey(key)).toEqual({ account: "ana@exemplo.com.br", folder: "Pasta/Sub pasta", uid: 42 });
		// The same message in two accounts is two rows.
		expect(rowKey("INBOX", 1, "a@x")).not.toBe(rowKey("INBOX", 1, "b@x"));
		expect(rowKey("INBOX", 1, null)).toBe(rowKey("INBOX", 1));
	});
});

describe("merging accounts", () => {
	test("newest first across accounts", () => {
		const a = stream("a", [[3, 300], [2, 100]], 2);
		const b = stream("b", [[9, 200], [8, 50]], 2);
		const { rows, blocked } = merge([a, b]);
		expect(rows.map((r) => `${r.account}:${r.item.uid}`)).toEqual(["a:3", "b:9", "a:2", "b:8"]);
		expect(blocked).toEqual([]);
	});

	test("stops where an account has more on the server than loaded", () => {
		// a: 2 of 4 loaded; its third message could be newer than b's older ones.
		const a = stream("a", [[4, 400], [3, 300], [2, 250], [1, 10]], 2);
		const b = stream("b", [[9, 350], [8, 200], [7, 100]], 3);
		const { rows, blocked } = merge([a, b]);
		expect(rows.map((r) => `${r.account}:${r.item.uid}`)).toEqual(["a:4", "b:9", "a:3"]);
		expect(blocked).toEqual(["a"]);
		expect(hasMore(a)).toBe(true);
		expect(nextPage(a, 10)).toEqual([2, 1]);
		expect(nextPage(a, 1)).toEqual([2]);
	});

	test("the next page goes on in date order", () => {
		const a = stream("a", [[4, 400], [3, 300], [2, 250], [1, 10]], 2);
		const b = stream("b", [[9, 350], [8, 200], [7, 100]], 3);
		// Load a's next page, as the list does near its end.
		a.items.push(msg(2, 250), msg(1, 10));
		a.asked = 4;
		const { rows, blocked } = merge([a, b]);
		expect(rows.map((r) => `${r.account}:${r.item.uid}`)).toEqual(["a:4", "b:9", "a:3", "a:2", "b:8", "b:7", "a:1"]);
		expect(blocked).toEqual([]);
		expect(totalOf([a, b])).toBe(7);
	});

	test("messages gone meanwhile do not hold the list up", () => {
		// a asked for 3 UIDs, the server returned 2 (one was deleted): nothing more to load.
		const a: Stream = { account: "a", uids: [5, 4, 3], items: [msg(5, 500), msg(3, 300)], asked: 3 };
		const { rows, blocked } = merge([a, stream("b", [[1, 400]], 1)]);
		expect(rows.map((r) => r.item.uid)).toEqual([5, 1, 3]);
		expect(blocked).toEqual([]);
	});

	test("an empty account and no accounts", () => {
		expect(merge([])).toEqual({ rows: [], blocked: [] });
		const { rows } = merge([stream("a", [], 0), stream("b", [[1, 1]], 1)]);
		expect(rows.map((r) => r.account)).toEqual(["b"]);
	});

	test("an account with nothing loaded yet blocks at once", () => {
		const { rows, blocked } = merge([stream("a", [[1, 1]], 0), stream("b", [[2, 2]], 1)]);
		expect(rows).toEqual([]);
		expect(blocked).toEqual(["a"]);
	});
});

describe("account marks and counts", () => {
	test("each account has its own colour, steady with the accounts' order", () => {
		const ids = ["a", "b", "c"];
		const colours = ids.map((id) => accountColor(ids, id));
		expect(new Set(colours).size).toBe(3);
		expect(accountColor(ids, "b")).toBe(colours[1]);
		// The first colour is the default label colour: no account gets it.
		expect(colours).not.toContain("slate");
	});

	test("unread mail of every account", () => {
		expect(unreadTotal(new Map([["a", 3], ["b", 0], ["c", 12]]))).toBe(15);
		expect(unreadTotal(new Map([["a", -1]]))).toBe(0);
	});
});
