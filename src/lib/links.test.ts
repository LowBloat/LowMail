import { describe, expect, test } from "bun:test";
import { clickedLink, followLink, isSafeLink, normalizeLink, routeLink, splitLinks, type LinkActions } from "./links";

describe("normalizeLink", () => {
	test("completes what is typed in the link dialog", () => {
		expect(normalizeLink("lowmail.test/docs")).toBe("https://lowmail.test/docs");
		expect(normalizeLink("http://x.test")).toBe("http://x.test");
		expect(normalizeLink("ana@lowmail.test")).toBe("mailto:ana@lowmail.test");
		expect(normalizeLink("mailto:ana@lowmail.test")).toBe("mailto:ana@lowmail.test");
		expect(normalizeLink("tel:+5511999990000")).toBe("tel:+5511999990000");
		expect(normalizeLink("localhost:8080/x")).toBe("https://localhost:8080/x");
	});

	test("refuses other schemes and texts", () => {
		for (const input of ["javascript:alert(1)", "data:text/html,x", "two words", "  "]) expect(normalizeLink(input)).toBeNull();
	});
});

test("isSafeLink", () => {
	for (const href of ["https://a.test", "HTTP://a.test", " mailto:a@b.test", "tel:1", "sms:1", "#top"]) expect(isSafeLink(href)).toBe(true);
	for (const href of ["javascript:alert(1)", "file:///etc/passwd", "a.test", "", null]) expect(isSafeLink(href)).toBe(false);
});

describe("routeLink", () => {
	const route = (href: string) => {
		const r = routeLink(href);
		return r && `${r.kind} ${"url" in r ? r.url : r.id}`;
	};

	test("web, phone and SMS addresses leave the app", () => {
		expect(route("https://a.test/x?y=1#z")).toBe("open https://a.test/x?y=1#z");
		expect(route("HTTP://A.test")).toBe("open HTTP://A.test");
		expect(route("tel:+55 11 99999-0000")).toBe("open tel:+55 11 99999-0000");
		expect(route("sms:+5511999990000")).toBe("open sms:+5511999990000");
	});

	test("e-mail addresses open the composer", () => {
		expect(route("mailto:ana@a.test?subject=Hi")).toBe("mail mailto:ana@a.test?subject=Hi");
		expect(route("MAILTO:ana@a.test")).toBe("mail MAILTO:ana@a.test");
	});

	test("anchors stay in the message", () => {
		expect(route("#part-2")).toBe("anchor part-2");
	});

	test("addresses without a scheme are web addresses", () => {
		expect(route("//cdn.a.test/x")).toBe("open https://cdn.a.test/x");
		expect(route("\\\\a.test\\x")).toBe("open https:\\\\a.test\\x");
		expect(route("www.a.test")).toBe("open https://www.a.test");
		expect(route("a.test:8080/x")).toBe("open https://a.test:8080/x");
		expect(route("ana@a.test")).toBe("mail mailto:ana@a.test");
	});

	test("reads the address as browsers do", () => {
		expect(route("  https://a.test/\n long")).toBe("open https://a.test/ long");
		expect(route("java\nscript:alert(1)")).toBe("refused javascript:alert(1)");
		expect(routeLink(" \n ")).toBeNull();
	});

	test("refuses everything else", () => {
		for (const href of ["javascript:alert(1)", "data:text/html,x", "file:///etc/passwd", "ftp://a.test/x", "magnet:?xt=1", "/relative", "?q", "https://", "https:///", "tel:", "vbscript:x"]) {
			expect(route(href)).toBe(`refused ${href}`);
		}
	});
});

describe("followLink", () => {
	function actions(confirm = true) {
		const log: string[] = [];
		const act: LinkActions = {
			anchor: (id) => log.push(`anchor ${id}`),
			mail: (url) => log.push(`mail ${url}`),
			confirm: async (shown, actual) => {
				log.push(`confirm ${shown} ${actual}`);
				return confirm;
			},
			open: (url) => log.push(`open ${url}`),
			refused: (url) => log.push(`refused ${url}`),
		};
		return { log, act };
	}

	test("does one thing for each kind of link", async () => {
		const { log, act } = actions();
		for (const href of ["#a", "mailto:ana@a.test", "https://a.test/", "irc://a.test", ""]) await followLink(href, null, act);
		expect(log).toEqual(["anchor a", "mail mailto:ana@a.test", "open https://a.test/", "refused irc://a.test"]);
	});

	test("asks before a link whose text shows another site", async () => {
		const yes = actions(true);
		await followLink("https://evil.test/x", "bank.test", yes.act);
		expect(yes.log).toEqual(["confirm bank.test evil.test", "open https://evil.test/x"]);
		const no = actions(false);
		await followLink("https://evil.test/x", "bank.test", no.act);
		expect(no.log).toEqual(["confirm bank.test evil.test"]);
	});

	test("shows the real host of international names", async () => {
		const { log, act } = actions(false);
		await followLink("https://аpple.com/", "apple.com", act);
		expect(log).toEqual(["confirm apple.com xn--pple-43d.com"]);
	});
});

describe("clickedLink", () => {
	const link = {} as Element;
	const element = { nodeType: 1, closest: (selector: string) => (selector === "a[href]" ? link : null) };
	const click = (button: number, target: unknown, keys = {}) => clickedLink({ button, target, ...keys } as MouseEvent);

	test("left and middle clicks, with any modifier", () => {
		expect(click(0, element)).toBe(link);
		expect(click(1, element)).toBe(link);
		expect(click(0, element, { ctrlKey: true })).toBe(link);
		expect(click(0, element, { shiftKey: true })).toBe(link);
		expect(click(0, element, { metaKey: true })).toBe(link);
	});

	test("not the right button", () => {
		expect(click(2, element)).toBeNull();
	});

	test("a click on the text of a link", () => {
		expect(click(0, { nodeType: 3, parentElement: element })).toBe(link);
		expect(click(0, { nodeType: 9, parentElement: null })).toBeNull();
	});
});

describe("splitLinks", () => {
	const links = (text: string) => splitLinks(text).filter((p) => p.href).map((p) => p.href);

	test("keeps the text whole", () => {
		const text = "Sala 3, https://meet.a.test/abc-def?pwd=1. Dúvidas: ana@a.test!";
		expect(splitLinks(text).map((p) => p.text).join("")).toBe(text);
		expect(links(text)).toEqual(["https://meet.a.test/abc-def?pwd=1", "mailto:ana@a.test"]);
	});

	test("leaves the punctuation around an address out", () => {
		expect(links("(see https://a.test/x) and www.b.test, ok")).toEqual(["https://a.test/x", "https://www.b.test"]);
		expect(links("https://a.test/wiki/X_(y)")).toEqual(["https://a.test/wiki/X_(y)"]);
	});

	test("finds nothing in plain text", () => {
		expect(splitLinks("Rua A, 10")).toEqual([{ text: "Rua A, 10" }]);
		expect(splitLinks("")).toEqual([]);
		expect(links("javascript:alert(1) and @ana and 10:30")).toEqual([]);
	});

	test("does not search texts so long that it would freeze the window", () => {
		const long = `https://a.test ${"a".repeat(300_000)}`;
		expect(splitLinks(long.slice(0, 20_000))[0].href).toBe("https://a.test");
		const start = performance.now();
		expect(splitLinks(long)).toEqual([{ text: long }]);
		expect(performance.now() - start).toBeLessThan(1000);
	});
});
