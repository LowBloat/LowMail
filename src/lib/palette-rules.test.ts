import { describe, expect, test } from "bun:test";
import { isAvailable, type Command, type Shell } from "./commands";
import { isPaletteKey, keepsCtrlK, PALETTE_DIALOG, type KeyTarget } from "./palette-keys";
import { BUILTIN_RULES, folderCommandApplies, moveDestinations, ruleFor, switchableAccounts, type PaletteContext } from "./palette-rules";
import type { Flags, Folder } from "./types";

const flags = (extra: Partial<Flags> = {}): Flags => ({ seen: false, flagged: false, answered: false, forwarded: false, draft: false, deleted: false, junk: false, ...extra });

const base: PaletteContext = {
	view: "mail",
	composing: false,
	hasSource: false,
	hasMessage: false,
	targets: [],
	junkFolder: "Junk",
	theme: "system",
	density: "comfortable",
	layout: "columns",
	updatesSupported: true,
};

/** Whether the built-in command `id` is listed in `shell` with this context. */
function listed(id: string, extra: Partial<PaletteContext> = {}, shell: Shell = "web") {
	const command: Command = { id, group: "g", label: id, run: () => {}, ...ruleFor(id, () => ({ ...base, ...extra })) };
	return isAvailable(command, shell);
}

const folder = (path: string, selectable = true): Folder => ({
	path,
	name: path,
	displayPath: path,
	parent: null,
	delimiter: "/",
	depth: 0,
	role: null,
	subscribed: true,
	selectable,
	canHaveChildren: true,
	total: 0,
	unread: 0,
});

const MESSAGE_COMMANDS = ["message.archive", "message.delete", "message.junk", "message.markRead", "message.flag", "message.move", "message.copy"];

describe("built-in command availability", () => {
	test("desktop-only and web-only commands follow the shell", () => {
		expect(listed("account.add", {}, "desktop")).toBe(true);
		expect(listed("account.add", {}, "web")).toBe(false);
		expect(listed("app.updates", {}, "desktop")).toBe(true);
		expect(listed("app.updates", {}, "web")).toBe(false);
		expect(listed("app.updates", { updatesSupported: false }, "desktop")).toBe(false);
		expect(listed("account.signOut", {}, "web")).toBe(true);
		expect(listed("account.signOut", {}, "desktop")).toBe(false);
		expect(BUILTIN_RULES["account.add"].shell).toBe("desktop");
		expect(BUILTIN_RULES["app.updates"].shell).toBe("desktop");
		expect(BUILTIN_RULES["account.signOut"].shell).toBe("web");
	});

	test("commands without a rule are always listed", () => {
		for (const shell of ["web", "desktop"] as const) {
			expect(listed("compose", {}, shell)).toBe(true);
			expect(listed("app.shortcuts", { view: "settings", composing: true }, shell)).toBe(true);
		}
	});

	test("message commands need targets on the mail screen", () => {
		const one = { targets: [{ folder: "INBOX", flags: flags() }] };
		for (const id of MESSAGE_COMMANDS) {
			expect(listed(id)).toBe(false);
			expect(listed(id, one)).toBe(true);
			expect(listed(id, { ...one, composing: true })).toBe(false);
			expect(listed(id, { ...one, view: "contacts" })).toBe(false);
		}
	});

	test("reply and forward need a source message; print and source an open one", () => {
		for (const id of ["message.reply", "message.replyAll", "message.forward"]) {
			expect(listed(id)).toBe(false);
			expect(listed(id, { hasSource: true })).toBe(true);
			expect(listed(id, { hasSource: true, composing: true })).toBe(false);
		}
		for (const id of ["message.print", "message.source"]) {
			expect(listed(id, { hasSource: true })).toBe(false);
			expect(listed(id, { hasMessage: true })).toBe(true);
			expect(listed(id, { hasMessage: true, view: "settings" })).toBe(false);
		}
	});

	test("flag commands offer only what changes something", () => {
		const read = { targets: [{ folder: "INBOX", flags: flags({ seen: true, flagged: true }) }] };
		expect(listed("message.markRead", read)).toBe(false);
		expect(listed("message.markUnread", read)).toBe(true);
		expect(listed("message.flag", read)).toBe(false);
		expect(listed("message.unflag", read)).toBe(true);
		// A row not loaded yet could be either way: both are offered.
		const unknown = { targets: [{ folder: "INBOX" }] };
		for (const id of ["message.markRead", "message.markUnread", "message.flag", "message.unflag"]) expect(listed(id, unknown)).toBe(true);
	});

	test("junk is hidden when every target is already in the junk folder", () => {
		expect(listed("message.junk", { targets: [{ folder: "Junk", flags: flags() }] })).toBe(false);
		expect(listed("message.junk", { targets: [{ folder: "Junk" }, { folder: "INBOX" }] })).toBe(true);
	});

	test("appearance commands are hidden for the current value", () => {
		expect(listed("theme.dark", { theme: "dark" })).toBe(false);
		expect(listed("theme.light", { theme: "dark" })).toBe(true);
		expect(listed("theme.system", { theme: "system" })).toBe(false);
		expect(listed("density.compact", { density: "compact" })).toBe(false);
		expect(listed("density.comfortable", { density: "compact" })).toBe(true);
		expect(listed("layout.list", { layout: "list" })).toBe(false);
		expect(listed("layout.rows", { layout: "list" })).toBe(true);
	});

	test("go to contacts is hidden on the contacts screen", () => {
		expect(listed("go.contacts", { view: "contacts" })).toBe(false);
		expect(listed("go.contacts", { view: "settings" })).toBe(true);
	});

	test("the context is read only when availability is asked", () => {
		let reads = 0;
		const r = ruleFor("message.archive", () => {
			reads++;
			return base;
		});
		expect(reads).toBe(0);
		r.when?.();
		expect(reads).toBe(1);
		expect(ruleFor("compose", () => base).when).toBeUndefined();
	});
});

describe("provided commands", () => {
	test("go to folder is hidden for the folder on screen", () => {
		const mail = { view: "mail" as const, composing: false };
		expect(folderCommandApplies(mail, "INBOX", false, "INBOX")).toBe(false);
		expect(folderCommandApplies(mail, "INBOX", false, "Sent")).toBe(true);
		expect(folderCommandApplies(mail, "INBOX", true, "INBOX")).toBe(true);
		expect(folderCommandApplies({ ...mail, composing: true }, "INBOX", false, "INBOX")).toBe(true);
		expect(folderCommandApplies({ ...mail, view: "contacts" }, "INBOX", false, "INBOX")).toBe(true);
	});

	test("move destinations: none without targets, never the single source folder or a non-selectable one", () => {
		const folders = [folder("INBOX"), folder("Archive"), folder("Parent", false)];
		expect(moveDestinations(base, folders)).toEqual([]);
		const fromInbox = { ...base, targets: [{ folder: "INBOX" }] };
		expect(moveDestinations(fromInbox, folders).map((f) => f.path)).toEqual(["Archive"]);
		const mixed = { ...base, targets: [{ folder: "INBOX" }, { folder: "Archive" }] };
		expect(moveDestinations(mixed, folders).map((f) => f.path)).toEqual(["INBOX", "Archive"]);
		expect(moveDestinations({ ...fromInbox, composing: true }, folders)).toEqual([]);
	});

	test("switch account: desktop only, without the current account", () => {
		const accounts = [{ id: "a" }, { id: "b" }];
		expect(switchableAccounts("web", accounts, "a")).toEqual([]);
		expect(switchableAccounts("desktop", accounts, "a")).toEqual([{ id: "b" }]);
	});
});

describe("palette key", () => {
	const key = (extra: Partial<KeyboardEvent>) => ({ ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, key: "k", ...extra });

	test("Ctrl+K on Windows and Linux, Command+K on macOS", () => {
		expect(isPaletteKey(key({ ctrlKey: true }), false)).toBe(true);
		expect(isPaletteKey(key({ ctrlKey: true, key: "K" }), false)).toBe(true);
		expect(isPaletteKey(key({ metaKey: true }), false)).toBe(false);
		expect(isPaletteKey(key({ metaKey: true }), true)).toBe(true);
		expect(isPaletteKey(key({ ctrlKey: true }), true)).toBe(false);
		expect(isPaletteKey(key({ ctrlKey: true, shiftKey: true }), false)).toBe(false);
		expect(isPaletteKey(key({ ctrlKey: true, key: "j" }), false)).toBe(false);
	});

	const el = (tagName: string, extra: Partial<KeyTarget> = {}, inPalette = false): KeyTarget => ({
		tagName,
		closest: (selector: string) => (inPalette && selector === PALETTE_DIALOG ? {} : null),
		...extra,
	});

	test("text fields and the editor keep Ctrl+K", () => {
		expect(keepsCtrlK(el("TEXTAREA"))).toBe(true);
		expect(keepsCtrlK(el("DIV", { isContentEditable: true }))).toBe(true);
		expect(keepsCtrlK(el("IFRAME"))).toBe(true);
		for (const type of ["text", "search", "email", "url", "tel", "password", "number", "TEXT"]) expect(keepsCtrlK(el("INPUT", { type }))).toBe(true);
		expect(keepsCtrlK(el("input", { type: "text" }))).toBe(true);
	});

	test("the palette's own field, buttons, checkboxes and the page open the palette", () => {
		expect(keepsCtrlK(el("INPUT", { type: "text" }, true))).toBe(false);
		expect(keepsCtrlK(el("INPUT", { type: "checkbox" }))).toBe(false);
		expect(keepsCtrlK(el("INPUT", { type: "radio" }))).toBe(false);
		expect(keepsCtrlK(el("BUTTON"))).toBe(false);
		expect(keepsCtrlK(el("DIV", { isContentEditable: false }))).toBe(false);
		expect(keepsCtrlK(el("BODY"))).toBe(false);
		expect(keepsCtrlK(null)).toBe(false);
		expect(keepsCtrlK({})).toBe(false);
	});
});
