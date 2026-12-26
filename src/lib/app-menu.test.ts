import { describe, expect, test } from "bun:test";
import { appMenu, describeNativeMenu, isModKey, runNativeMenuAction } from "./app-menu";

const key = (k: string, mods: { ctrl?: boolean; meta?: boolean; alt?: boolean; shift?: boolean } = {}) => ({
	key: k,
	ctrlKey: !!mods.ctrl,
	metaKey: !!mods.meta,
	altKey: !!mods.alt,
	shiftKey: !!mods.shift,
});

describe("isModKey", () => {
	test("Ctrl on Windows and Linux", () => {
		expect(isModKey(key("k", { ctrl: true }), "k", false)).toBe(true);
		expect(isModKey(key("K", { ctrl: true }), "k", false)).toBe(true);
		expect(isModKey(key("k", { meta: true }), "k", false)).toBe(false);
	});

	test("Command on macOS, leaving Ctrl+K to text fields", () => {
		expect(isModKey(key("k", { meta: true }), "k", true)).toBe(true);
		expect(isModKey(key("k", { ctrl: true }), "k", true)).toBe(false);
		expect(isModKey(key("k", { ctrl: true, meta: true }), "k", true)).toBe(false);
	});

	test("other modifiers and keys do not count", () => {
		expect(isModKey(key("k", { ctrl: true, shift: true }), "k", false)).toBe(false);
		expect(isModKey(key("k", { ctrl: true, alt: true }), "k", false)).toBe(false);
		expect(isModKey(key("j", { ctrl: true }), "k", false)).toBe(false);
		expect(isModKey(key("k"), "k", false)).toBe(false);
	});
});

describe("describeNativeMenu", () => {
	const log: string[] = [];
	const about = { label: "About LowMail", action: () => log.push("about") };
	const menus = [
		appMenu("file", "File", [
			{ label: "New message", shortcut: "Ctrl+N", action: () => log.push("new") },
			{ separator: true },
			{ label: "Contacts", disabled: true, action: () => log.push("contacts") },
		]),
		appMenu("view", "View", [
			{ label: "Dark theme", checked: true, action: () => log.push("dark") },
			{ label: "Dark theme", checked: false, action: () => log.push("again") },
		]),
	];

	test("describes every entry for the backend", () => {
		expect(describeNativeMenu(menus, about).bar).toEqual({
			about: { id: "about", label: "About LowMail" },
			menus: [
				{
					label: "File",
					entries: [
						{ id: "file/New message", label: "New message", accelerator: "CmdOrCtrl+N" },
						{ separator: true },
						{ id: "file/Contacts", label: "Contacts", disabled: true },
					],
				},
				{
					label: "View",
					entries: [
						{ id: "view/Dark theme", label: "Dark theme", checked: true },
						{ id: "view/Dark theme#2", label: "Dark theme", checked: false },
					],
				},
			],
		});
	});

	test("runs the action of the entry clicked", () => {
		const { actions } = describeNativeMenu(menus, about);
		for (const id of ["about", "file/New message", "file/Contacts", "view/Dark theme#2", "gone"]) runNativeMenuAction(id, actions);
		expect(log).toEqual(["about", "new", "again"]);
	});
});
