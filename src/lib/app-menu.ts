/** Application menus (File, Message, View, Help). Windows and Linux show them in
 * the title bar; macOS puts them in the global menu bar. */
import { invoke, listen, windowOs } from "./host";

export const IS_MAC = windowOs === "macos";

type ModKeyEvent = Pick<KeyboardEvent, "ctrlKey" | "metaKey" | "altKey" | "shiftKey" | "key">;

/** Ctrl+`key` on Windows and Linux, Command+`key` on macOS. Ctrl stays free on
 * macOS, where text fields use it (Ctrl+K deletes to the end of the line). */
export function isModKey(e: ModKeyEvent, key: string, mac = IS_MAC): boolean {
	const mod = mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
	return mod && !e.altKey && !e.shiftKey && e.key.toLowerCase() === key;
}

export interface MenuItem {
	label: string;
	/** Written for Windows ("Ctrl+T") and shown in the platform's notation. The
	 * shortcut itself lives elsewhere. */
	shortcut?: string;
	disabled?: boolean;
	/** Shown as a check box when defined. */
	checked?: boolean;
	action: () => unknown;
}

export type MenuEntry = MenuItem | { separator: true };

export interface AppMenu {
	id: string;
	label: string;
	entries: MenuEntry[];
}

export function isSeparator(entry: MenuEntry): entry is { separator: true } {
	return "separator" in entry;
}

/** Drops omitted entries (`false`, `null`) and separators at the edges or next to each other. */
export function appMenu(id: string, label: string, entries: Array<MenuEntry | false | null | undefined>): AppMenu {
	const out: MenuEntry[] = [];
	for (const entry of entries) {
		if (!entry) continue;
		if (isSeparator(entry) && (!out.length || isSeparator(out[out.length - 1]))) continue;
		out.push(entry);
	}
	while (out.length && isSeparator(out[out.length - 1])) out.pop();
	return { id, label, entries: out };
}

/** "Ctrl+Shift+Enter" reads "⌘⇧Enter" on macOS. */
export function shortcutLabel(keys: string, mac = IS_MAC): string {
	return mac ? keys.replace("Ctrl+", "⌘").replace("Shift+", "⇧").replace("Alt+", "⌥") : keys;
}

/** Native accelerator for a shortcut hint: Ctrl is Command on macOS. */
export function accelerator(shortcut: string | undefined): string | undefined {
	return shortcut?.replace(/^Ctrl\+/, "CmdOrCtrl+");
}

/** An entry of the menu bar as the backend receives it (set_app_menu). */
export type NativeMenuEntry = { separator: true } | { id: string; label: string; accelerator?: string; disabled?: boolean; checked?: boolean };

export interface NativeMenuBar {
	about: { id: string; label: string };
	menus: { label: string; entries: NativeMenuEntry[] }[];
}

/** The description of `menus` for the backend, and the action of each entry
 * id. Ids are the menu id and the label, so a click that crosses a rebuild
 * (an entry added or removed above) still runs the entry it was meant for. */
export function describeNativeMenu(menus: AppMenu[], about: MenuItem): { bar: NativeMenuBar; actions: Map<string, () => unknown> } {
	const actions = new Map<string, () => unknown>([["about", about.action]]);
	const describe = (menu: AppMenu, entry: MenuEntry): NativeMenuEntry => {
		if (isSeparator(entry)) return { separator: true };
		const base = `${menu.id}/${entry.label}`;
		let id = base;
		for (let n = 2; actions.has(id); n++) id = `${base}#${n}`;
		// The id is taken even when disabled, so the others do not shift.
		actions.set(id, entry.disabled ? () => {} : entry.action);
		const keys = accelerator(entry.shortcut);
		return {
			id,
			label: entry.label,
			...(keys && { accelerator: keys }),
			...(entry.disabled && { disabled: true }),
			...(entry.checked !== undefined && { checked: entry.checked }),
		};
	};
	return {
		bar: {
			about: { id: "about", label: about.label },
			menus: menus.map((menu) => ({ label: menu.label, entries: menu.entries.map((entry) => describe(menu, entry)) })),
		},
		actions,
	};
}

let menuActions = new Map<string, () => unknown>();
let menuListener: Promise<unknown> | null = null;

/** Runs the action of the entry chosen in the native menu bar. */
export function runNativeMenuAction(id: string, actions = menuActions): void {
	const action = actions.get(id);
	if (action) void Promise.resolve(action()).catch((e) => console.error(`Menu action ${id} failed:`, e));
}

/** Replaces the macOS menu bar with `menus`. The backend adds the
 * application menu (About, Hide, Quit), the standard Edit menu, so Command+C
 * and friends keep working in text fields, and the Window menu; it reports
 * clicks as the `app-menu` event with the entry's id. */
export async function setNativeAppMenu(menus: AppMenu[], about: MenuItem): Promise<void> {
	const { bar, actions } = describeNativeMenu(menus, about);
	menuActions = actions;
	menuListener ??= listen<{ id: string }>("app-menu", (e) => runNativeMenuAction(e.id));
	await menuListener;
	await invoke("set_app_menu", { ...bar });
}
