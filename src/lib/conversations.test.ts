import { describe, expect, test } from "bun:test";
import { aggregate, joinConversation, messageToOpen, messagesOf, peopleLabel, rowKeys, shortName, withoutMessages } from "./conversations";
import type { Flags, MessageSummary } from "./types";

function msg(uid: number, date: number, from: string, extra: Partial<Omit<MessageSummary, "flags">> & { flags?: Partial<Flags> } = {}): MessageSummary {
	const { flags, ...rest } = extra;
	return {
		uid,
		folder: "INBOX",
		messageId: `${uid}@x`,
		subject: `Subject ${uid}`,
		from: [{ name: from, email: `${from.toLowerCase().split(" ")[0]}@x.com` }],
		to: [{ name: "Alice", email: "alice@lowmail.test" }],
		cc: [],
		date,
		size: 100,
		flags: { seen: true, flagged: false, answered: false, forwarded: false, draft: false, deleted: false, junk: false, keywords: [], ...flags },
		hasAttachments: false,
		priority: "normal",
		inReplyTo: null,
		listUnsubscribe: false,
		...rest,
	};
}

describe("a conversation's row", () => {
	const members = [
		msg(3, 300, "Bruno Lima", { subject: "Re: Plan", flags: { seen: false, keywords: ["$label1"] } }),
		msg(1, 100, "Ana Souza", { subject: "Plan" }),
		msg(2, 200, "Alice", { from: [{ name: "Alice", email: "alice@lowmail.test" }], hasAttachments: true, flags: { flagged: true, keywords: ["$Label1", "Work"] } }),
	];

	test("sums up its messages", () => {
		const row = aggregate(members, 4)!;
		expect(row.uid).toBe(3);
		expect(row.date).toBe(300);
		expect(row.subject).toBe("Plan");
		expect(row.count).toBe(4);
		expect(row.flags.seen).toBe(false);
		expect(row.flags.flagged).toBe(true);
		expect(row.flags.keywords).toEqual(["$Label1", "Work"]);
		expect(row.hasAttachments).toBe(true);
		expect(row.size).toBe(300);
		expect(row.people.map((a) => a.email)).toEqual(["ana@x.com", "alice@lowmail.test", "bruno@x.com"]);
		expect(aggregate([], 2)).toBeUndefined();
	});

	test("names recipients in Sent", () => {
		const row = aggregate([msg(1, 1, "Alice", { to: [{ email: "b@x" }], cc: [{ email: "c@x" }] }), msg(2, 2, "Alice", { to: [{ email: "B@x" }] })], 2, true)!;
		expect(row.people.map((a) => a.email)).toEqual(["b@x", "c@x"]);
	});

	test("labels people shortly, with me", () => {
		const isMine = (e: string) => e === "alice@lowmail.test";
		expect(peopleLabel(aggregate(members, 3)!.people, isMine, "me")).toBe("Ana, me, Bruno");
		const many = ["Ana", "Bia", "Caio", "Davi", "Eva"].map((n) => ({ name: n, email: `${n}@x` }));
		expect(peopleLabel(many, isMine, "me")).toBe("Ana … Davi, Eva");
		expect(shortName({ email: "joao.silva@x.com" })).toBe("joao.silva");
		expect(shortName({ name: '"Silva, João"', email: "j@x" })).toBe("Silva");
	});

	test("opens on the oldest unread message, else the latest", () => {
		expect(messageToOpen(members)?.uid).toBe(3);
		const unread = [msg(1, 100, "A", { flags: { seen: false } }), msg(2, 200, "B", { flags: { seen: false } })];
		expect(messageToOpen(unread)?.uid).toBe(1);
		expect(messageToOpen([msg(1, 100, "A"), msg(2, 50, "B")])?.uid).toBe(1);
	});

	test("joins the reading pane's conversation without copies", () => {
		const copy = { ...msg(9, 250, "Ana"), folder: "Sent", messageId: "2@x" };
		const out = joinConversation([members[1], copy], members);
		expect(out.map((m) => `${m.folder}:${m.uid}`)).toEqual(["INBOX:1", "Sent:9", "INBOX:3"]);
	});
});

describe("rows and messages", () => {
	const groups = [["a1", "a2", "a3"], ["b1"], ["c1", "c2"]];
	const conversations = new Map(groups.map((g) => [g[0], g]));

	test("a row per conversation, its messages under it when expanded", () => {
		expect(rowKeys(groups, new Set())).toEqual(["a1", "b1", "c1"]);
		expect(rowKeys(groups, new Set(["c1", "b1"]))).toEqual(["a1", "b1", "c1", "c2"]);
	});

	test("a collapsed conversation's row stands for all its messages", () => {
		expect(messagesOf(["c1", "b1", "a1"], conversations, new Set())).toEqual(["c1", "c2", "b1", "a1", "a2", "a3"]);
		// Expanded: each row is its own message.
		expect(messagesOf(["a1", "a3"], conversations, new Set(["a1"]))).toEqual(["a1", "a3"]);
		// Not grouped: the rows themselves.
		expect(messagesOf(["x", "y"], new Map(), new Set())).toEqual(["x", "y"]);
		expect(messagesOf(["a1", "a1"], conversations, new Set())).toEqual(["a1", "a2", "a3"]);
	});

	test("removing messages keeps the rest of each conversation", () => {
		const { groups: left, renamed } = withoutMessages(groups, new Set(["a1", "b1", "c2"]));
		expect(left).toEqual([["a2", "a3"], ["c1"]]);
		expect([...renamed]).toEqual([["a1", "a2"]]);
	});
});
