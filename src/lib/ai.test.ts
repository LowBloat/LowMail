import { describe, expect, test } from "bun:test";
import { blocks, ownPlainText, plainAnswer, searchFromAnswer, splice, spans, today } from "./ai";

describe("AI answers", () => {
	test("bold runs, unclosed markers kept", () => {
		expect(spans("pay **R$ 120** by **Friday**")).toEqual([
			{ text: "pay ", bold: false },
			{ text: "R$ 120", bold: true },
			{ text: " by ", bold: false },
			{ text: "Friday", bold: true },
		]);
		expect(spans("a ** b")).toEqual([{ text: "a ** b", bold: false }]);
	});

	test("summary blocks", () => {
		const text = "- Ana sends the **report**\n* Bob agrees\n\nAction items:\n1. Reply by **12/03**\n## Notes\nPlain line <script>alert(1)</script>";
		expect(blocks(text)).toEqual([
			{ kind: "bullet", spans: [{ text: "Ana sends the ", bold: false }, { text: "report", bold: true }] },
			{ kind: "bullet", spans: [{ text: "Bob agrees", bold: false }] },
			{ kind: "heading", spans: [{ text: "Action items:", bold: false }] },
			{ kind: "bullet", spans: [{ text: "Reply by ", bold: false }, { text: "12/03", bold: true }] },
			{ kind: "heading", spans: [{ text: "Notes", bold: false }] },
			// Markup stays text: it is shown with text nodes, never as HTML.
			{ kind: "text", spans: [{ text: "Plain line <script>alert(1)</script>", bold: false }] },
		]);
	});

	test("plain text for the editor", () => {
		expect(plainAnswer("```\nOlá **Ana**,\r\n\r\n\r\n\r\nAté quinta.\n```")).toBe("Olá Ana,\n\nAté quinta.");
	});

	test("the search query in an answer", () => {
		expect(searchFromAnswer("`from:banco has:attachment after:2026-02-01 before:2026-03-01`")).toBe("from:banco has:attachment after:2026-02-01 before:2026-03-01");
		expect(searchFromAnswer("\nQuery: subject:fatura in:all\nThis finds…")).toBe("subject:fatura in:all");
		expect(searchFromAnswer('"exact phrase"')).toBe('"exact phrase"');
		expect(searchFromAnswer("'is:unread'")).toBe("is:unread");
		expect(searchFromAnswer("")).toBe("");
	});

	test("today in the local time zone", () => {
		expect(today(new Date(2026, 0, 5, 23, 30))).toBe("2026-01-05");
	});
});

describe("plain-text drafts", () => {
	test("the user's own words, without quote or signature", () => {
		expect(ownPlainText("Hi Ana,\r\n\r\nsure.\n\n-- \nBob\n> quoted")).toBe("Hi Ana,\n\nsure.");
		expect(ownPlainText("Thanks\nOn Monday Ana wrote:\n> Can you?\n> Yes")).toBe("Thanks\nOn Monday Ana wrote:");
		expect(ownPlainText("")).toBe("");
	});

	test("splice replaces a selection and clamps it", () => {
		expect(splice("hello world", 6, 11, "there")).toBe("hello there");
		expect(splice("abc", 1, 1, "X")).toBe("aXbc");
		expect(splice("abc", 5, 9, "!")).toBe("abc!");
		expect(splice("abc", 2, 1, "-")).toBe("ab-c");
	});
});
