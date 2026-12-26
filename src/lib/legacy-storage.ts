/**
 * Carries over what the Tauri builds kept in their webview's localStorage.
 * This build runs on another origin and data folder, so it starts empty; on
 * its first start the backend reads the old storage and the entries the new
 * one lacks are written here, once.
 */
import { invoke } from "./host";

/** Set once the import ran, so it never runs again. */
export const LEGACY_IMPORTED_KEY = "lowmail.legacyImported";

/** Every entry the app keeps in localStorage; the backend returns only these
 * (internal/legacystore). */
export const LEGACY_KEYS = [
	"lowmail.account",
	"lowmail.folders.collapsed",
	"lowmail.folders.width",
	"lowmail.list.width",
	"lowmail.list.height",
	"lowmail.palette.recent",
	"ca-scheme",
];

/** How long the start waits for the backend before going on without. */
const TIMEOUT_MS = 3000;

type Storage = Pick<globalThis.Storage, "getItem" | "setItem">;

/** Writes each entry the storage does not have yet, sets the marker and
 * returns the keys written. */
export function applyLegacyStorage(storage: Storage, found: Record<string, unknown>): string[] {
	const written: string[] = [];
	for (const key of LEGACY_KEYS) {
		const value = found[key];
		if (typeof value !== "string" || storage.getItem(key) !== null) continue;
		storage.setItem(key, value);
		written.push(key);
	}
	storage.setItem(LEGACY_IMPORTED_KEY, new Date().toISOString());
	return written;
}

/** Runs the import on the first start; true when it wrote something. Never
 * throws: a failure leaves the marker unset, and the next start tries again. */
export async function importLegacyStorage(): Promise<boolean> {
	try {
		if (localStorage.getItem(LEGACY_IMPORTED_KEY) !== null) return false;
		const found = await Promise.race([
			invoke<Record<string, unknown> | null>("legacy_storage"),
			new Promise<never>((_, reject) => setTimeout(() => reject(new Error("timed out")), TIMEOUT_MS)),
		]);
		return applyLegacyStorage(localStorage, found ?? {}).length > 0;
	} catch (e) {
		console.error("The interface state of the previous version could not be carried over:", e);
		return false;
	}
}
