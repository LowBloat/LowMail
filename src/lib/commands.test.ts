import { describe, expect, test } from "bun:test";
import {
	CommandRegistry,
	RECENT_LIMIT,
	RECENT_SHOWN,
	fuzzyScore,
	isAvailable,
	loadRecent,
	matchScore,
	normalize,
	pushRecent,
	rank,
	recentBonus,
	saveRecent,
	type Command,
} from "./commands";

const cmd = (id: string, extra: Partial<Command> = {}): Command => ({ id, group: "g", label: id, run: () => {}, ...extra });

function ids(sections: { commands: Command[] }[]) {
	return sections.flatMap((s) => s.commands.map((c) => c.id));
}

describe("fuzzyScore", () => {
	test("ignores case and accents", () => {
		expect(normalize("Ação Já")).toBe("acao ja");
		expect(normalize("Đã gửi")).toBe("da gui");
		expect(fuzzyScore("acao", "Ação")).not.toBeNull();
		expect(fuzzyScore("CAIXA", "Caixa de entrada")).not.toBeNull();
	});

	test("an empty query matches anything with no score", () => {
		expect(fuzzyScore("", "Inbox")).toBe(0);
		expect(fuzzyScore("   ", "Inbox")).toBe(0);
	});

	test("letters must appear in order", () => {
		expect(fuzzyScore("xyz", "Inbox")).toBeNull();
		expect(fuzzyScore("xobni", "Inbox")).toBeNull();
		expect(fuzzyScore("ibx", "Inbox")).not.toBeNull();
		expect(fuzzyScore("a", "")).toBeNull();
	});

	test("prefix beats word start beats inside beats scattered letters", () => {
		const prefix = fuzzyScore("arq", "Arquivar")!;
		const word = fuzzyScore("arq", "Mover para Arquivo")!;
		const inside = fuzzyScore("rqu", "Arquivar")!;
		const scattered = fuzzyScore("avr", "Arquivar")!;
		expect(prefix).toBeGreaterThan(word);
		expect(word).toBeGreaterThan(inside);
		expect(inside).toBeGreaterThan(scattered);
	});

	test("a shorter text wins among prefixes", () => {
		expect(fuzzyScore("rep", "Reply")!).toBeGreaterThan(fuzzyScore("rep", "Reply all")!);
	});

	test("initials of words score higher than letters inside words", () => {
		// "mr" as the initials of "Mark as read" versus scattered inside "summary".
		expect(fuzzyScore("mar", "Mark as read")!).toBeGreaterThan(fuzzyScore("mar", "sumario")!);
		expect(fuzzyScore("mr", "Marcar como lida / Mark read")!).toBeGreaterThan(fuzzyScore("mr", "summer")!);
	});

	test("prefers an occurrence at the start of a word", () => {
		// "pro" inside "approve" first, then as a word in "Projects".
		expect(fuzzyScore("pro", "Approve / Projects")!).toBeGreaterThan(fuzzyScore("pro", "Approve")!);
	});

	test("letters in order always match, even when a later word start would not fit", () => {
		// "s" of "msgs" inside "Mensagens"; jumping to the "S" of "Spam" would leave "g" unmatched.
		expect(fuzzyScore("msgs", "Mensagens / Spam")).not.toBeNull();
		expect(matchScore("msgs", "Mensagens / Spam")).not.toBeNull();
		expect(fuzzyScore("abl", "Trabalho / Arquivo")).not.toBeNull();
		expect(fuzzyScore("ma", "Mensagens / Arquivo")).not.toBeNull();
		// Still prefers the word start when the rest fits after it.
		expect(fuzzyScore("ms", "Mensagens / Spam")!).toBeGreaterThan(fuzzyScore("ms", "Mensagens")!);
	});
});

describe("matchScore", () => {
	test("every word must match the label or a keyword", () => {
		expect(matchScore("tema escuro", "Tema: Escuro")).not.toBeNull();
		expect(matchScore("dark", "Tema: Escuro", ["dark mode"])).not.toBeNull();
		expect(matchScore("tema verde", "Tema: Escuro", ["theme"])).toBeNull();
	});

	test("the label counts more than keywords", () => {
		expect(matchScore("theme", "Theme: Dark")!).toBeGreaterThan(matchScore("theme", "Tema: Escuro", ["theme"])!);
	});

	test("the whole query inside the label adds a bonus", () => {
		const together = matchScore("mark read", "Mark read")!;
		const apart = matchScore("mark read", "Mark message as already read")!;
		expect(together).toBeGreaterThan(apart);
	});

	test("matches nested folder paths", () => {
		expect(matchScore("proj 2026", "Trabalho / Projetos / 2026")).not.toBeNull();
		expect(matchScore("tp26", "Trabalho / Projetos / 2026")).not.toBeNull();
	});
});

describe("recent commands", () => {
	test("most recent first, without repeats, capped", () => {
		let recent: string[] = [];
		for (const id of ["a", "b", "a", "c"]) recent = pushRecent(recent, id);
		expect(recent).toEqual(["c", "a", "b"]);
		for (let i = 0; i < 20; i++) recent = pushRecent(recent, `x${i}`);
		expect(recent.length).toBe(RECENT_LIMIT);
		expect(recent[0]).toBe("x19");
	});

	test("the latest gets the biggest bonus", () => {
		expect(recentBonus(["a", "b"], "a")).toBeGreaterThan(recentBonus(["a", "b"], "b"));
		expect(recentBonus(["a", "b"], "z")).toBe(0);
	});

	test("storage that fails or holds junk gives an empty list", () => {
		const broken = {
			getItem: () => {
				throw new Error("blocked");
			},
			setItem: () => {
				throw new Error("blocked");
			},
		};
		expect(loadRecent(broken, "k")).toEqual([]);
		expect(() => saveRecent(broken, "k", ["a"])).not.toThrow();
		expect(loadRecent({ getItem: () => "{not json", setItem: () => {} }, "k")).toEqual([]);
		expect(loadRecent({ getItem: () => '{"a":1}', setItem: () => {} }, "k")).toEqual([]);
		expect(loadRecent({ getItem: () => '["a", 3, "b"]', setItem: () => {} }, "k")).toEqual(["a", "b"]);
		expect(loadRecent(undefined, "k")).toEqual([]);
	});

	test("saved and loaded back", () => {
		const data = new Map<string, string>();
		const storage = { getItem: (k: string) => data.get(k) ?? null, setItem: (k: string, v: string) => void data.set(k, v) };
		saveRecent(storage, "k", ["b", "a"]);
		expect(loadRecent(storage, "k")).toEqual(["b", "a"]);
	});
});

describe("registry", () => {
	test("register and unregister", () => {
		const r = new CommandRegistry();
		const off = r.register([cmd("a"), cmd("b")]);
		expect(r.all().map((c) => c.id)).toEqual(["a", "b"]);
		off();
		expect(r.all()).toEqual([]);
	});

	test("a later registration with the same id replaces, and the old unregister leaves it", () => {
		const r = new CommandRegistry();
		const first = cmd("a", { label: "first" });
		const second = cmd("a", { label: "second" });
		const offFirst = r.register(first);
		r.register(second);
		offFirst();
		expect(r.all()).toEqual([second]);
	});

	test("providers build commands from state each time", () => {
		const r = new CommandRegistry();
		let folders = ["INBOX"];
		const off = r.registerProvider("folders", () => folders.map((f) => cmd(`folder:${f}`)));
		expect(r.all().map((c) => c.id)).toEqual(["folder:INBOX"]);
		folders = ["INBOX", "Work"];
		expect(r.all().map((c) => c.id)).toEqual(["folder:INBOX", "folder:Work"]);
		off();
		expect(r.all()).toEqual([]);
	});

	test("registered commands win over provided ones; a failing provider offers nothing", () => {
		const r = new CommandRegistry();
		const own = cmd("x", { label: "own" });
		r.register(own);
		r.registerProvider("p", () => [cmd("x", { label: "provided" }), cmd("y")]);
		r.registerProvider("bad", () => {
			throw new Error("boom");
		});
		expect(r.all().map((c) => c.label)).toEqual(["own", "y"]);
	});
});

describe("availability", () => {
	test("shell and context", () => {
		let open = false;
		const desktopOnly = cmd("d", { shell: "desktop" });
		const webOnly = cmd("w", { shell: "web" });
		const needsMessage = cmd("m", { when: () => open });
		const throws = cmd("t", {
			when: () => {
				throw new Error("state not ready");
			},
		});
		expect(isAvailable(desktopOnly, "desktop")).toBe(true);
		expect(isAvailable(desktopOnly, "web")).toBe(false);
		expect(isAvailable(webOnly, "web")).toBe(true);
		expect(isAvailable(webOnly, "desktop")).toBe(false);
		expect(isAvailable(needsMessage, "web")).toBe(false);
		open = true;
		expect(isAvailable(needsMessage, "web")).toBe(true);
		expect(isAvailable(throws, "web")).toBe(false);

		const r = new CommandRegistry();
		r.register([desktopOnly, webOnly, needsMessage, throws, cmd("always")]);
		expect(r.available("web").map((c) => c.id)).toEqual(["w", "m", "always"]);
		open = false;
		expect(r.available("desktop").map((c) => c.id)).toEqual(["d", "always"]);
	});
});

describe("rank", () => {
	function registry() {
		const r = new CommandRegistry();
		r.defineGroup({ id: "mail", label: () => "Mail", order: 10 });
		r.defineGroup({ id: "view", label: () => "View", order: 20 });
		r.register([
			cmd("theme.dark", { group: "view", label: "Theme: Dark", keywords: ["dark mode"] }),
			cmd("compose", { group: "mail", label: "Compose", keywords: ["new message"] }),
			cmd("reply", { group: "mail", label: "Reply" }),
			cmd("replyAll", { group: "mail", label: "Reply all" }),
			cmd("move:Archive", { group: "mail", label: "Move to Archive", searchOnly: true }),
		]);
		return r;
	}

	test("without a query: groups in order, search-only commands left out", () => {
		const r = registry();
		const sections = rank(r, r.available("web"), "", []);
		expect(sections.map((s) => s.id)).toEqual(["mail", "view"]);
		expect(ids(sections)).toEqual(["compose", "reply", "replyAll", "theme.dark"]);
	});

	test("without a query: recent commands first, once, only when available", () => {
		const r = registry();
		const available = r.available("web").filter((c) => c.id !== "reply");
		const sections = rank(r, available, "", ["theme.dark", "reply", "move:Archive", "replyAll"]);
		expect(sections[0]).toEqual({ id: "recent", commands: [available.find((c) => c.id === "theme.dark")!, available.find((c) => c.id === "replyAll")!] });
		expect(ids(sections)).toEqual(["theme.dark", "replyAll", "compose"]);
	});

	test("at most RECENT_SHOWN recent commands", () => {
		const r = new CommandRegistry();
		const list = Array.from({ length: 10 }, (_, i) => cmd(`c${i}`));
		r.register(list);
		const sections = rank(r, r.available("web"), "", list.map((c) => c.id));
		expect(sections[0].commands.length).toBe(RECENT_SHOWN);
	});

	test("with a query: one section, best match first", () => {
		const r = registry();
		const sections = rank(r, r.available("web"), "rep", []);
		expect(sections.map((s) => s.id)).toEqual(["results"]);
		expect(ids(sections)).toEqual(["reply", "replyAll"]);
	});

	test("with a query: keywords find commands and search-only ones appear", () => {
		const r = registry();
		expect(ids(rank(r, r.available("web"), "dark", []))).toEqual(["theme.dark"]);
		expect(ids(rank(r, r.available("web"), "new msg", []))).toEqual(["compose"]);
		expect(ids(rank(r, r.available("web"), "archive", []))).toEqual(["move:Archive"]);
	});

	test("with a query: a recent command floats up among similar matches", () => {
		const r = registry();
		expect(ids(rank(r, r.available("web"), "reply", ["replyAll"]))).toEqual(["replyAll", "reply"]);
	});

	test("nothing matches: no sections", () => {
		const r = registry();
		expect(rank(r, r.available("web"), "zzzz", [])).toEqual([]);
	});

	test("labels and keywords may be functions (they follow the language)", () => {
		const r = new CommandRegistry();
		let lang = "en";
		r.register(cmd("contacts", { label: () => (lang === "en" ? "Go to contacts" : "Ir para os contatos"), keywords: () => ["people"] }));
		expect(ids(rank(r, r.available("web"), "contatos", []))).toEqual([]);
		lang = "pt";
		expect(ids(rank(r, r.available("web"), "contatos", []))).toEqual(["contacts"]);
		expect(ids(rank(r, r.available("web"), "people", []))).toEqual(["contacts"]);
	});
});
