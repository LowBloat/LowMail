import { describe, expect, test } from "bun:test";
import { DAY_MS, afterDays, choiceOf, dueCount, sortItems } from "./followup";
import type { FollowUpItem } from "./types";

const item = (id: string, due: boolean, dueAt: number): FollowUpItem => ({ id, kind: "noReply", due, dueAt, subject: id, people: [], folder: "Sent", uid: 1, messageId: null, sentAt: 0 });

describe("the editor's reminder", () => {
	test("days count from sending", () => {
		expect(afterDays(3)).toEqual({ afterMs: 3 * DAY_MS });
	});

	test("the menu shows the choice of a draft", () => {
		expect(choiceOf(null)).toBe("off");
		expect(choiceOf(undefined)).toBe("off");
		expect(choiceOf(afterDays(1))).toBe("1");
		expect(choiceOf(afterDays(7))).toBe("7");
		// Another span (from an older draft) or a date is "custom".
		expect(choiceOf(afterDays(2))).toBe("custom");
		expect(choiceOf({ at: Date.UTC(2027, 0, 1) })).toBe("custom");
	});
});

describe("the Follow up list", () => {
	test("due ones first, oldest first; then the ones waiting, soonest first", () => {
		const list = [item("later", false, 500), item("old", true, 100), item("soon", false, 300), item("new", true, 200)];
		expect(sortItems(list).map((i) => i.id)).toEqual(["old", "new", "soon", "later"]);
		expect(list[0].id).toBe("later");
		expect(dueCount(list)).toBe(2);
	});
});
