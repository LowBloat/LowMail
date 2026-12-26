/**
 * Keyboard shortcuts of the mail view (Gmail and Roundcube habits). Ignored
 * while typing and while a dialog is open.
 */
import { isDesktop } from "./api";
import { app } from "./state/app.svelte";
import { compose } from "./state/compose.svelte";
import { mail, parseKey } from "./state/mail.svelte";
import { outbox } from "./state/outbox.svelte";

export interface ShortcutHelp {
	keys: string[];
	label: string;
}

/** Shown in the help dialog (labels are i18n keys). */
export const SHORTCUTS: ShortcutHelp[] = [
	{ keys: ["C"], label: "shortcuts.compose" },
	{ keys: ["R"], label: "shortcuts.reply" },
	{ keys: ["A"], label: "shortcuts.replyAll" },
	{ keys: ["F"], label: "shortcuts.forward" },
	{ keys: ["J", "↓"], label: "shortcuts.next" },
	{ keys: ["K", "↑"], label: "shortcuts.previous" },
	{ keys: ["Enter"], label: "shortcuts.open" },
	{ keys: ["Esc"], label: "shortcuts.close" },
	{ keys: ["Del", "#"], label: "shortcuts.delete" },
	{ keys: ["Shift+Del"], label: "shortcuts.deleteForever" },
	{ keys: ["E"], label: "shortcuts.archive" },
	{ keys: ["!"], label: "shortcuts.junk" },
	{ keys: ["V"], label: "shortcuts.move" },
	{ keys: ["U"], label: "shortcuts.toggleRead" },
	{ keys: ["S", "*"], label: "shortcuts.flag" },
	{ keys: ["/"], label: "shortcuts.search" },
	{ keys: ["Ctrl+Space", "↓"], label: "shortcuts.searchSuggest" },
	{ keys: ["Ctrl+A"], label: "shortcuts.selectAll" },
	{ keys: ["F5"], label: "shortcuts.refresh" },
	{ keys: ["Ctrl+Enter"], label: "shortcuts.send" },
	{ keys: ["Z"], label: "shortcuts.undoSend" },
	{ keys: ["?"], label: "shortcuts.help" },
	// command-palette
	{ keys: ["Ctrl+K"], label: "shortcuts.palette" },
	// labels-snooze-schedule
	{ keys: ["L"], label: "shortcuts.labels" },
	{ keys: ["B"], label: "shortcuts.snooze" },
	// conversations
	{ keys: ["→", "←"], label: "shortcuts.conversation" },
];

export { isPaletteKey, keepsCtrlK } from "./palette-keys";

/** The compose editor's keys (handled by the editor itself). */
export const EDITOR_SHORTCUTS: ShortcutHelp[] = [
	{ keys: ["Ctrl+B", "Ctrl+I", "Ctrl+U"], label: "shortcuts.editorFormat" },
	{ keys: ["Ctrl+Shift+X"], label: "shortcuts.editorStrike" },
	{ keys: ["Ctrl+K"], label: "shortcuts.editorLink" },
	{ keys: ["Ctrl+Shift+7", "Ctrl+Shift+8"], label: "shortcuts.editorLists" },
	{ keys: ["Ctrl+]", "Ctrl+["], label: "shortcuts.editorIndent" },
	{ keys: ["Ctrl+Shift+B"], label: "shortcuts.editorQuote" },
	{ keys: ["Ctrl+Shift+L", "Ctrl+Shift+E", "Ctrl+Shift+R"], label: "shortcuts.editorAlign" },
	{ keys: ["Ctrl+Z", "Ctrl+Y"], label: "shortcuts.editorUndo" },
	{ keys: ["Ctrl+S"], label: "shortcuts.editorSave" },
];

function typing(target: EventTarget | null) {
	const el = target as HTMLElement | null;
	return !!el?.closest?.("input, textarea, select, [contenteditable=''], [contenteditable='true'], iframe");
}

/** The button or link with the focus: Enter is its own. */
function button(target: EventTarget | null) {
	return (target as HTMLElement | null)?.closest?.<HTMLElement>("button, a, [role='button']");
}

/** Moves in the list, which takes Enter back from the last button pressed. */
function step(by: 1 | -1, e: KeyboardEvent) {
	button(e.target)?.blur();
	mail.move(by, e.shiftKey);
}

/** Attached to forms with date and time pickers: their parts are not inputs,
 * so Enter in them does not submit the form by itself. */
export function submitOnEnter(form: HTMLFormElement) {
	form.addEventListener("keydown", (e) => {
		if (e.key !== "Enter" || e.defaultPrevented || (e.target as Element).getAttribute("role") !== "spinbutton") return;
		e.preventDefault();
		form.requestSubmit();
	});
}

export function modalOpen() {
	return !!document.querySelector('[role="dialog"][aria-modal="true"], [role="alertdialog"], dialog[open], [role="menu"]:not([data-state="closed"])');
}

/** The message the reply/forward shortcuts and commands act on. */
export function source() {
	const key = mail.open ?? mail.focused;
	return key ? parseKey(key) : null;
}

export function handleShortcut(e: KeyboardEvent) {
	if (e.defaultPrevented || typing(e.target) || modalOpen()) return;
	// Undo send works on any screen while the snackbar counts down.
	if (e.key.toLowerCase() === "z" && !e.ctrlKey && !e.metaKey && !e.altKey && outbox.current?.status === "waiting") {
		e.preventDefault();
		void outbox.undo();
		return;
	}
	if (app.view !== "mail" || compose.visible) return;
	const ctrl = e.ctrlKey || e.metaKey;
	const k = e.key;
	let handled = true;
	if (ctrl && k.toLowerCase() === "a") mail.selectAll();
	else if (ctrl || e.altKey) handled = false;
	else if (k === "c" || k === "n") void compose.open("new");
	// The Scheduled and Follow up lists have no messages to move between or act on.
	else if (mail.listless) handled = false;
	else if (k === "r" && source()) void compose.open("reply", source());
	else if (k === "a" && source()) void compose.open("replyAll", source());
	else if (k === "f" && source()) void compose.open("forward", source());
	else if (k === "j" || k === "ArrowDown") step(1, e);
	else if (k === "k" || k === "ArrowUp") step(-1, e);
	else if (k === "Enter" && button(e.target)) handled = false;
	else if ((k === "Enter" || k === "o") && mail.focused) void mail.openRow(mail.focused);
	else if ((k === "ArrowRight" || k === "ArrowLeft") && !e.shiftKey) handled = mail.expand(k === "ArrowRight");
	else if (k === "Escape") {
		if (mail.selected.size) mail.selectNone();
		else mail.closeMessage();
	} else if (k === "Delete" || k === "#") void mail.remove(undefined, e.shiftKey);
	else if (k === "e") void mail.archive();
	else if (k === "!") void mail.junk(true);
	else if (k === "v" || k === "m") window.dispatchEvent(new CustomEvent("lm:move"));
	else if (k === "u") void mail.toggleRead();
	else if (k === "U") void mail.setFlags(mail.targets, { seen: false });
	else if (k === "I") void mail.setFlags(mail.targets, { seen: true });
	else if (k === "s" || k === "*") void mail.toggleFlag();
	else if (k === "/") window.dispatchEvent(new CustomEvent("lm:search"));
	else if (k === "l" && mail.targets.length) window.dispatchEvent(new CustomEvent("lm:labels"));
	else if (k === "b" && mail.targets.length) window.dispatchEvent(new CustomEvent("lm:snooze"));
	else if (k === "F5" && isDesktop) mail.refresh();
	else handled = false;
	if (handled) e.preventDefault();
}
