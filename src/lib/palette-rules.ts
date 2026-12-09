/**
 * When LowMail's built-in palette commands apply. Pure functions over a plain
 * snapshot of the app state, so the rules can be tested without the state
 * modules (palette-commands.ts builds the snapshot and wires them in).
 */
import type { Command, Shell } from "./commands";
import type { Flags, Folder, Settings } from "./types";

export interface PaletteContext {
	view: "mail" | "agenda" | "contacts" | "settings";
	/** The message editor is in front. */
	composing: boolean;
	/** A message the reply/forward commands act on (open or focused). */
	hasSource: boolean;
	/** A message is open in the reading pane. */
	hasMessage: boolean;
	/** The selected (or focused) messages; `flags` is undefined for rows not loaded yet. */
	targets: { folder: string; flags?: Flags }[];
	junkFolder?: string;
	theme: Settings["theme"];
	density: Settings["density"];
	layout: Settings["layout"];
	updatesSupported: boolean;
}

export interface Rule {
	shell?: Shell;
	when?: (c: PaletteContext) => boolean;
}

/** The mail screen is showing (not the editor), so message commands apply. */
export const inMail = (c: Pick<PaletteContext, "view" | "composing">) => c.view === "mail" && !c.composing;
export const hasTargets = (c: PaletteContext) => inMail(c) && c.targets.length > 0;
const hasSource = (c: PaletteContext) => inMail(c) && c.hasSource;
const hasMessage = (c: PaletteContext) => inMail(c) && c.hasMessage;
/** Some target has (or may have, not loaded yet) the flag state `test` checks. */
const someFlag = (test: (f: Flags) => boolean) => (c: PaletteContext) => hasTargets(c) && c.targets.some((t) => !t.flags || test(t.flags));

/** Rules of the static built-in commands, by command id; commands not listed always apply. */
export const BUILTIN_RULES: Record<string, Rule> = {
	"message.reply": { when: hasSource },
	"message.replyAll": { when: hasSource },
	"message.forward": { when: hasSource },
	"message.archive": { when: hasTargets },
	"message.delete": { when: hasTargets },
	"message.junk": { when: (c) => hasTargets(c) && c.targets.some((t) => t.folder !== c.junkFolder) },
	"message.markRead": { when: someFlag((f) => !f.seen) },
	"message.markUnread": { when: someFlag((f) => f.seen) },
	"message.flag": { when: someFlag((f) => !f.flagged) },
	"message.unflag": { when: someFlag((f) => f.flagged) },
	"message.move": { when: hasTargets },
	"message.copy": { when: hasTargets },
	"message.print": { when: hasMessage },
	"message.source": { when: hasMessage },
	"go.contacts": { when: (c) => c.view !== "contacts" },
	"theme.system": { when: (c) => c.theme !== "system" },
	"theme.light": { when: (c) => c.theme !== "light" },
	"theme.dark": { when: (c) => c.theme !== "dark" },
	"density.compact": { when: (c) => c.density !== "compact" },
	"density.comfortable": { when: (c) => c.density !== "comfortable" },
	"layout.columns": { when: (c) => c.layout !== "columns" },
	"layout.rows": { when: (c) => c.layout !== "rows" },
	"layout.list": { when: (c) => c.layout !== "list" },
	"account.add": { shell: "desktop" },
	"account.signOut": { shell: "web" },
	"app.updates": { shell: "desktop", when: (c) => c.updatesSupported },
};

/** The `shell` and `when` of a built-in command, reading the context only when asked. */
export function ruleFor(id: string, context: () => PaletteContext): Pick<Command, "shell" | "when"> {
	const rule = BUILTIN_RULES[id];
	const when = rule?.when;
	return { shell: rule?.shell, when: when && (() => when(context())) };
}

/** "Go to <folder>" applies unless that folder is already on screen. */
export function folderCommandApplies(c: Pick<PaletteContext, "view" | "composing">, current: string, searchEverywhere: boolean, path: string): boolean {
	return !inMail(c) || current !== path || searchEverywhere;
}

/** Folders the targets can be moved to: none without targets; not the one folder they are all in. */
export function moveDestinations(c: PaletteContext, folders: Folder[]): Folder[] {
	if (!hasTargets(c)) return [];
	const from = new Set(c.targets.map((t) => t.folder));
	return folders.filter((f) => f.selectable && !(from.size === 1 && from.has(f.path)));
}

/** Accounts to switch to: desktop only, never the current one. */
export function switchableAccounts<A extends { id: string }>(shell: Shell, accounts: A[], currentId: string | undefined): A[] {
	return shell === "desktop" ? accounts.filter((a) => a.id !== currentId) : [];
}
