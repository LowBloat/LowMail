/**
 * The command palette's keyboard shortcut and where it is left alone. No
 * application state here, so it is tested on its own.
 */
import { isModKey } from "./app-menu";

type KeyEvent = Parameters<typeof isModKey>[0];

/** Ctrl+K (Command+K on macOS) opens the command palette. */
export function isPaletteKey(e: KeyEvent, mac?: boolean) {
	return isModKey(e, "k", mac);
}

/** What `keepsCtrlK` looks at in the key event's target (an element in the app). */
export interface KeyTarget {
	tagName?: string;
	type?: string;
	isContentEditable?: boolean;
	closest?(selector: string): unknown;
}

/** Input types where the user types text: Ctrl+K there edits the text
 * (deletes to the end of the line with the Emacs key theme on Linux). */
const TEXT_INPUTS = new Set(["", "text", "search", "email", "url", "tel", "password", "number"]);

/** The palette's own search field: Ctrl+K there closes the palette. */
export const PALETTE_DIALOG = "dialog.ca-cmd-dialog";

/** Text fields keep Ctrl+K for themselves: the message editor (insert a link),
 * multi-line and single-line fields. Not the palette's own field. */
export function keepsCtrlK(target: EventTarget | KeyTarget | null): boolean {
	const el = target as KeyTarget | null;
	const tag = el?.tagName?.toUpperCase();
	if (!el || !tag) return false;
	if (tag === "TEXTAREA" || tag === "IFRAME" || el.isContentEditable) return true;
	if (tag !== "INPUT") return false;
	if (!TEXT_INPUTS.has((el.type ?? "").toLowerCase())) return false;
	return !el.closest?.(PALETTE_DIALOG);
}
