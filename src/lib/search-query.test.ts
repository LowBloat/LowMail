import { describe, expect, test } from "bun:test";
import { en } from "./i18n/en";
import { pt } from "./i18n/pt";
import {
	OPERATORS,
	OPERATOR_HINTS,
	VALUE_HINTS,
	ageDate,
	applySuggestion,
	folderValue,
	fromPanel,
	parseDate,
	parseQuery,
	parseSize,
	quoteValue,
	resolveFolder,
	suggest,
	toPanel,
	tokenize,
	withPanel,
	type FolderLike,
} from "./search-query";

// A fixed "today": Wednesday, 3 December 2026.
const NOW = new Date(2026, 11, 3, 15, 30);
const q = (text: string) => parseQuery(text, NOW);

describe("parseQuery", () => {
	test("empty text matches everything", () => {
		expect(q("")).toEqual({ query: null, folder: null, everywhere: false, errors: [] });
		expect(q("   ").query).toBeNull();
	});

	test("plain words are ANDed text terms", () => {
		expect(q("relatório mensal").query).toEqual({
			kind: "and",
			terms: [
				{ kind: "text", value: "relatório" },
				{ kind: "text", value: "mensal" },
			],
		});
		expect(q("one").query).toEqual({ kind: "text", value: "one" });
	});

	test("address and text operators, quoted values", () => {
		expect(q('from:ana to:bob@x.com cc:carla subject:"status report" body:fatura').query).toEqual({
			kind: "and",
			terms: [
				{ kind: "from", value: "ana" },
				{ kind: "to", value: "bob@x.com" },
				{ kind: "cc", value: "carla" },
				{ kind: "subject", value: "status report" },
				{ kind: "body", value: "fatura" },
			],
		});
		expect(q('FROM:"Ana Souza"').query).toEqual({ kind: "from", value: "Ana Souza" });
	});

	test("quoted phrases stay whole", () => {
		expect(q('"exact phrase" other').query).toEqual({
			kind: "and",
			terms: [
				{ kind: "text", value: "exact phrase" },
				{ kind: "text", value: "other" },
			],
		});
		// An unterminated quote runs to the end.
		expect(q('"open phrase').query).toEqual({ kind: "text", value: "open phrase" });
		expect(q('""').query).toBeNull();
	});

	test("flags and attachments", () => {
		const kinds = ["unread", "read", "flagged", "unflagged", "answered", "unanswered"];
		for (const k of kinds) expect(q(`is:${k}`).query).toEqual({ kind: k } as never);
		expect(q("is:UNREAD").query).toEqual({ kind: "unread" });
		expect(q("has:attachment").query).toEqual({ kind: "hasAttachment" });
		expect(q("has:attachments").query).toEqual({ kind: "hasAttachment" });
	});

	test("dates in both formats", () => {
		expect(q("before:2026-01-31 after:01/12/2025 on:2026/2/3").query).toEqual({
			kind: "and",
			terms: [
				{ kind: "before", date: "2026-01-31" },
				{ kind: "after", date: "2025-12-01" },
				{ kind: "on", date: "2026-02-03" },
			],
		});
	});

	test("relative ages become dates", () => {
		expect(q("older_than:7d").query).toEqual({ kind: "before", date: "2026-11-26" });
		expect(q("newer_than:2w").query).toEqual({ kind: "after", date: "2026-11-19" });
		expect(q("newer_than:3m").query).toEqual({ kind: "after", date: "2026-09-03" });
		expect(q("older_than:1y").query).toEqual({ kind: "before", date: "2025-12-03" });
	});

	test("sizes", () => {
		expect(q("larger:10k smaller:5M").query).toEqual({
			kind: "and",
			terms: [
				{ kind: "larger", bytes: 10240 },
				{ kind: "smaller", bytes: 5 * 1024 * 1024 },
			],
		});
	});

	test("negation", () => {
		expect(q("-is:read -from:spam -word -\"a b\"").query).toEqual({
			kind: "and",
			terms: [
				{ kind: "not", term: { kind: "read" } },
				{ kind: "not", term: { kind: "from", value: "spam" } },
				{ kind: "not", term: { kind: "text", value: "word" } },
				{ kind: "not", term: { kind: "text", value: "a b" } },
			],
		});
		// A lone dash is a word.
		expect(q("a - b").query).toEqual({
			kind: "and",
			terms: [
				{ kind: "text", value: "a" },
				{ kind: "text", value: "-" },
				{ kind: "text", value: "b" },
			],
		});
	});

	test("OR binds tighter than AND", () => {
		expect(q("from:a OR from:b is:unread").query).toEqual({
			kind: "and",
			terms: [
				{
					kind: "or",
					terms: [
						{ kind: "from", value: "a" },
						{ kind: "from", value: "b" },
					],
				},
				{ kind: "unread" },
			],
		});
		expect(q("a OR b OR c").query).toEqual({
			kind: "or",
			terms: [
				{ kind: "text", value: "a" },
				{ kind: "text", value: "b" },
				{ kind: "text", value: "c" },
			],
		});
		// Lower-case "or" is a word.
		expect(q("a or b").query?.kind).toBe("and");
	});

	test("groups and negated groups", () => {
		expect(q("-(is:flagged OR has:attachment) (from:a subject:b)").query).toEqual({
			kind: "and",
			terms: [
				{
					kind: "not",
					term: {
						kind: "or",
						terms: [{ kind: "flagged" }, { kind: "hasAttachment" }],
					},
				},
				{ kind: "from", value: "a" },
				{ kind: "subject", value: "b" },
			],
		});
		expect(q("(a b) OR c").query).toEqual({
			kind: "or",
			terms: [
				{
					kind: "and",
					terms: [
						{ kind: "text", value: "a" },
						{ kind: "text", value: "b" },
					],
				},
				{ kind: "text", value: "c" },
			],
		});
		expect(q("()").query).toBeNull();
	});

	test("in: picks the folder", () => {
		expect(q("in:Projetos from:ana")).toEqual({ query: { kind: "from", value: "ana" }, folder: "Projetos", everywhere: false, errors: [] });
		expect(q('in:"Caixa de entrada"').folder).toBe("Caixa de entrada");
		expect(q("in:all relatório")).toMatchObject({ everywhere: true, folder: null, query: { kind: "text", value: "relatório" } });
		expect(q("in:ALL").everywhere).toBe(true);
		expect(q("in:Sent in:all")).toMatchObject({ everywhere: true, folder: null });
	});

	test("errors", () => {
		const codes = (text: string) => q(text).errors.map((e) => e.code);
		expect(codes("from:")).toEqual(["missingValue"]);
		expect(codes("before:31/02/2026")).toEqual(["badDate"]);
		expect(codes("after:yesterday")).toEqual(["badDate"]);
		expect(codes("older_than:7x")).toEqual(["badAge"]);
		expect(codes("larger:big")).toEqual(["badSize"]);
		expect(codes("is:important")).toEqual(["badIs"]);
		expect(codes("has:pdf")).toEqual(["badHas"]);
		expect(codes("-in:all")).toEqual(["inPlacement"]);
		expect(codes("in:Sent OR in:Trash")).toEqual(["inPlacement", "inPlacement"]);
		expect(codes("(in:Sent)")).toEqual(["inPlacement"]);
		expect(codes("(a b")).toEqual(["unbalanced"]);
		expect(codes("a b)")).toEqual(["unbalanced"]);
		expect(codes("OR a")).toEqual(["danglingOr"]);
		expect(codes("a OR")).toEqual(["danglingOr"]);
		expect(q("is:important").errors[0].term).toBe("is:important");
		// The valid part still parses.
		expect(q("from:ana larger:big").query).toEqual({ kind: "from", value: "ana" });
	});

	test("unknown operators are words", () => {
		expect(q("http://lowmail.test foo:bar").query).toEqual({
			kind: "and",
			terms: [
				{ kind: "text", value: "http://lowmail.test" },
				{ kind: "text", value: "foo:bar" },
			],
		});
	});
});

describe("values", () => {
	test("parseDate", () => {
		expect(parseDate("2026-03-01")).toBe("2026-03-01");
		expect(parseDate("1/3/2026")).toBe("2026-03-01");
		expect(parseDate("29/02/2028")).toBe("2028-02-29");
		expect(parseDate("29/02/2026")).toBeNull();
		expect(parseDate("29/02/2100")).toBeNull();
		expect(parseDate("29/02/2000")).toBe("2000-02-29");
		expect(parseDate("2026-13-01")).toBeNull();
		expect(parseDate("31/04/2026")).toBeNull();
		expect(parseDate("2026-1")).toBeNull();
	});

	test("ageDate", () => {
		expect(ageDate("0d", NOW)).toBe("2026-12-03");
		expect(ageDate("1D", NOW)).toBe("2026-12-02");
		expect(ageDate("10", NOW)).toBeNull();
	});

	test("parseSize", () => {
		expect(parseSize("500")).toBe(500);
		expect(parseSize("10k")).toBe(10240);
		expect(parseSize("10KB")).toBe(10240);
		expect(parseSize("1.5M")).toBe(1572864);
		expect(parseSize("1,5m")).toBe(1572864);
		expect(parseSize("2G")).toBe(2 * 1024 ** 3);
		expect(parseSize("-1")).toBeNull();
		expect(parseSize("k")).toBeNull();
	});

	test("quoteValue", () => {
		expect(quoteValue("Sent")).toBe("Sent");
		expect(quoteValue("Caixa de entrada")).toBe('"Caixa de entrada"');
		expect(quoteValue('a"b c')).toBe('"ab c"');
	});
});

describe("tokenize", () => {
	test("spans include the dash", () => {
		const t = tokenize('-from:"a b" x');
		expect(t[0]).toMatchObject({ type: "term", start: 0, end: 11, neg: true, op: "from", value: "a b", quoted: true });
		expect(t[1]).toMatchObject({ start: 12, end: 13, value: "x", op: null });
	});
});

describe("folders", () => {
	const folders: FolderLike[] = [
		{ path: "INBOX", name: "INBOX", displayPath: "INBOX", role: "inbox", label: "Caixa de entrada" },
		{ path: "Sent", name: "Sent", displayPath: "Sent", role: "sent", label: "Enviados" },
		{ path: "Projetos", name: "Projetos", displayPath: "Projetos", role: null, label: "Projetos" },
		{ path: "Projetos/Relat&APM-rios", name: "Relatórios", displayPath: "Projetos/Relatórios", role: null, label: "Relatórios" },
	];

	test("resolveFolder", () => {
		expect(resolveFolder("inbox", folders)).toBe("INBOX");
		expect(resolveFolder("Caixa de entrada", folders)).toBe("INBOX");
		expect(resolveFolder("enviados", folders)).toBe("Sent");
		expect(resolveFolder("Đã gửi", folders)).toBe("Sent");
		expect(resolveFolder("hộp thư đến", folders)).toBe("INBOX");
		expect(resolveFolder("projetos", folders)).toBe("Projetos");
		expect(resolveFolder("projetos/relatorios", folders)).toBe("Projetos/Relat&APM-rios");
		expect(resolveFolder("Relatórios", folders)).toBe("Projetos/Relat&APM-rios");
		expect(resolveFolder("Projetos/Relat&APM-rios", folders)).toBe("Projetos/Relat&APM-rios");
		expect(resolveFolder("nowhere", folders)).toBeNull();
	});

	test("folderValue", () => {
		expect(folderValue({ role: "sent", displayPath: "Sent" })).toBe("sent");
		expect(folderValue({ role: null, displayPath: "Meus projetos/2026" })).toBe('"Meus projetos/2026"');
	});
});

describe("filter panel", () => {
	test("toPanel picks the operators the panel has controls for", () => {
		expect(toPanel("from:ana is:unread has:attachment after:01/02/2026 before:2026-03-01 in:all relatório is:answered")).toEqual({
			text: "from:ana relatório",
			unread: true,
			flagged: false,
			answered: true,
			unanswered: false,
			attachment: true,
			after: "2026-02-01",
			before: "2026-03-01",
			everywhere: true,
		});
	});

	test("negated, grouped and OR terms stay in the text", () => {
		const p = toPanel("-is:unread is:flagged OR has:attachment (is:answered) before:someday");
		expect(p.text).toBe("-is:unread is:flagged OR has:attachment (is:answered) before:someday");
		expect(p.unread || p.flagged || p.attachment || p.answered).toBe(false);
		expect(p.before).toBeNull();
	});

	test("fromPanel writes the controls back as operators", () => {
		expect(
			fromPanel({ text: "from:ana", unread: true, flagged: true, answered: false, unanswered: true, attachment: true, after: "2026-01-01", before: "2026-02-01", everywhere: true }),
		).toBe("from:ana is:unread is:flagged is:unanswered has:attachment after:2026-01-01 before:2026-02-01 in:all");
		expect(fromPanel(toPanel(""))).toBe("");
	});

	test("repeated date bounds keep the tightest one", () => {
		expect(withPanel("before:2026-01-01 before:2026-03-01 fatura", { unread: true })).toBe("fatura is:unread before:2026-01-01");
		expect(withPanel("before:2026-03-01 before:01/01/2026 fatura", { unread: true })).toBe("fatura is:unread before:2026-01-01");
		expect(withPanel("after:2026-03-01 after:2026-01-01", { flagged: true })).toBe("is:flagged after:2026-03-01");
		const p = toPanel("after:2026-01-01 before:2026-06-01 after:2026-02-01 before:2026-05-01");
		expect([p.after, p.before, p.text]).toEqual(["2026-02-01", "2026-05-01", ""]);
	});

	test("in:all replaces another folder", () => {
		expect(withPanel("in:Sent from:ana", { everywhere: true })).toBe("from:ana in:all");
		expect(withPanel("from:ana in:all", { everywhere: false })).toBe("from:ana");
	});

	test("withPanel round-trips and keeps meaning", () => {
		const text = "subject:x is:unread (a OR b)";
		expect(withPanel(text, { flagged: true })).toBe("subject:x (a OR b) is:unread is:flagged");
		expect(withPanel(text, { unread: false })).toBe("subject:x (a OR b)");
		const before = parseQuery(text, NOW).query;
		const after = parseQuery(withPanel(text, {}), NOW).query;
		expect(after).toEqual({ kind: "and", terms: before?.kind === "and" ? [before.terms[0], before.terms[2], before.terms[1]] : [] });
		// Duplicates collapse.
		expect(withPanel("is:unread x is:unread", {})).toBe("x is:unread");
	});
});

describe("suggest", () => {
	const ctx = { folders: [{ value: "sent", label: "Enviados" }, { value: "Projetos", label: "Projetos" }], now: NOW };
	const labels = (text: string, caret = text.length, explicit = false) => suggest(text, caret, { ...ctx, explicit }).items.map((i) => i.label);

	test("operators by prefix", () => {
		expect(labels("fr")).toEqual(["from:"]);
		expect(labels("ne")).toEqual(["newer_than:"]);
		expect(labels("o")).toEqual(["on:", "older_than:"]);
		expect(labels("-su")).toEqual(["subject:"]);
		expect(labels("")).toEqual([]);
		expect(labels("", 0, true)).toHaveLength(OPERATORS.length);
		expect(labels("zz")).toEqual([]);
		expect(labels('"quoted')).toEqual([]);
	});

	test("values of an operator", () => {
		expect(labels("is:")).toEqual(["is:unread", "is:read", "is:flagged", "is:unflagged", "is:answered", "is:unanswered"]);
		expect(labels("is:un")).toEqual(["is:unread", "is:unflagged", "is:unanswered"]);
		expect(labels("is:unread")).toEqual([]);
		expect(labels("has:")).toEqual(["has:attachment"]);
		expect(labels("in:")).toEqual(["in:all", "Enviados", "Projetos"]);
		expect(labels("in:env")).toEqual(["Enviados"]);
		expect(labels("before:")).toEqual(["before:2026-12-03", "before:2026-11-26", "before:2026-11-03", "before:2026-01-01"]);
		expect(labels("older_than:")).toEqual(["older_than:1d", "older_than:7d", "older_than:2w", "older_than:1m", "older_than:6m", "older_than:1y"]);
		expect(labels("larger:1")).toEqual(["larger:100k", "larger:1M", "larger:10M"]);
		expect(labels("subject:")).toEqual([]);
	});

	test("contacts for address operators", () => {
		expect(suggest("from:an", 7, ctx).contacts).toEqual({ op: "from", query: "an" });
		expect(suggest("from:a", 6, ctx).contacts).toBeNull();
		expect(suggest("cc:ana", 6, ctx).contacts).toEqual({ op: "cc", query: "ana" });
	});

	test("the word under the caret", () => {
		const s = suggest("x is: y", 5, ctx);
		expect([s.from, s.to]).toEqual([2, 5]);
		expect(suggest("x is:un y", 4, ctx).items.length).toBeGreaterThan(0);
		expect(suggest("abc", 1, ctx).items).toEqual([]);
	});

	test("applySuggestion", () => {
		const s1 = suggest("fr", 2, ctx);
		expect(applySuggestion("fr", s1, s1.items[0])).toEqual({ text: "from:", caret: 5 });
		const s2 = suggest("a is:un b", 7, ctx);
		const unread = s2.items.find((i) => i.label === "is:unread")!;
		expect(applySuggestion("a is:un b", s2, unread)).toEqual({ text: "a is:unread b", caret: 12 });
		const s3 = suggest("-is:f", 5, ctx);
		expect(applySuggestion("-is:f", s3, s3.items[0])).toEqual({ text: "-is:flagged ", caret: 12 });
	});

	test("every hint has a translation", () => {
		const keys = [...Object.values(OPERATOR_HINTS), ...Object.values(VALUE_HINTS)];
		expect(keys.filter((k) => !(k in pt))).toEqual([]);
		expect(keys.filter((k) => !(k in en))).toEqual([]);
	});
});

describe("label:", () => {
	const defs = [
		{ name: "Trabalho", keyword: "$label_trabalho" },
		{ name: "Casa nova", keyword: "$label_casa_nova" },
	];

	test("names resolve to keywords, any case; keywords work too", () => {
		expect(parseQuery("label:trabalho", new Date(), defs).query).toEqual({ kind: "keyword", value: "$label_trabalho" });
		expect(parseQuery('-label:"casa nova" from:ana', new Date(), defs).query).toEqual({
			kind: "and",
			terms: [{ kind: "not", term: { kind: "keyword", value: "$label_casa_nova" } }, { kind: "from", value: "ana" }],
		});
		expect(parseQuery("label:$label_trabalho", new Date(), defs).query).toEqual({ kind: "keyword", value: "$label_trabalho" });
	});

	test("an unknown label is a mistake", () => {
		expect(parseQuery("label:nada", new Date(), defs).errors).toEqual([{ code: "noLabel", term: "label:nada" }]);
		expect(parseQuery("label:", new Date(), defs).errors[0].code).toBe("missingValue");
	});

	test("suggestions list the labels, quoted when needed", () => {
		const s = suggest("label:ca", 8, { folders: [], labels: defs.map((d) => d.name) });
		expect(s.items.map((i) => i.insert)).toEqual(['label:"Casa nova" ']);
		expect(suggest("lab", 3, { folders: [] }).items.map((i) => i.insert)).toEqual(["label:"]);
	});
});
