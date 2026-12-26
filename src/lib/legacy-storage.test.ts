import { describe, expect, test } from "bun:test";
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { LEGACY_IMPORTED_KEY, LEGACY_KEYS, applyLegacyStorage } from "./legacy-storage";

function storage(entries: Record<string, string> = {}) {
	const map = new Map(Object.entries(entries));
	return { map, getItem: (key: string) => map.get(key) ?? null, setItem: (key: string, value: string) => void map.set(key, value) };
}

describe("applyLegacyStorage", () => {
	test("writes the entries found and the marker", () => {
		const s = storage();
		expect(applyLegacyStorage(s, { "lowmail.account": "a1", "ca-scheme": '"dark"' })).toEqual(["lowmail.account", "ca-scheme"]);
		expect(s.map.get("lowmail.account")).toBe("a1");
		expect(s.map.get("ca-scheme")).toBe('"dark"');
		expect(s.map.has(LEGACY_IMPORTED_KEY)).toBe(true);
	});

	test("keeps what this build already saved", () => {
		const s = storage({ "lowmail.list.width": "500" });
		expect(applyLegacyStorage(s, { "lowmail.list.width": "320" })).toEqual([]);
		expect(s.map.get("lowmail.list.width")).toBe("500");
	});

	test("takes no other key and no other type", () => {
		const s = storage();
		expect(applyLegacyStorage(s, { other: "x", "lowmail.account": 7 })).toEqual([]);
		expect([...s.map.keys()]).toEqual([LEGACY_IMPORTED_KEY]);
	});
});

test("every localStorage key of the app is carried over", () => {
	const src = join(import.meta.dir, "..");
	const keys = new Set<string>();
	for (const file of readdirSync(src, { recursive: true }) as string[]) {
		if (!/\.(ts|svelte)$/.test(file) || file.endsWith(".test.ts")) continue;
		const text = readFileSync(join(src, file), "utf8");
		if (!text.includes("localStorage")) continue;
		for (const [, key] of text.matchAll(/_KEY = "([^"]+)"/g)) keys.add(key);
	}
	keys.delete(LEGACY_IMPORTED_KEY);
	expect([...keys].sort()).toEqual(LEGACY_KEYS.filter((key) => key !== "ca-scheme").sort());
});
