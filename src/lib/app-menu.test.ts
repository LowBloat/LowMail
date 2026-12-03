import { describe, expect, test } from "bun:test";
import { isModKey } from "./app-menu";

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
