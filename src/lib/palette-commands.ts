/**
 * LowMail's own commands for the command palette. Each one calls the action
 * the buttons, menus and shortcuts already use, and says when it applies.
 */
import { tick } from "svelte";
import { toast } from "@codeatlasdev/ui";
import {
	AlarmClock,
	Archive,
	CircleArrowUp,
	Columns2,
	Copy,
	File,
	FileCode,
	Flag,
	FlagOff,
	Folder,
	FolderInput,
	Forward,
	Inbox,
	Keyboard,
	LogOut,
	Mail,
	MailOpen,
	Maximize2,
	MessagesSquare,
	Monitor,
	Moon,
	OctagonAlert,
	Printer,
	RefreshCw,
	Reply,
	ReplyAll,
	Rows2,
	Rows3,
	Rows4,
	Search,
	Send,
	SquarePen,
	Sun,
	Trash2,
	UserPlus,
	UserRound,
	Users,
} from "@lucide/svelte";
import { isDesktop } from "./api";
import { registry, type Command } from "./commands";
import { folderLabel, folderPathLabel } from "./format";
import { t } from "./i18n/index.svelte";
import { SETTINGS_ICONS, go, openSettings, settingsSectionLabel, settingsSections, switchAccount } from "./navigation";
import { folderCommandApplies, moveDestinations, ruleFor, switchableAccounts, type PaletteContext } from "./palette-rules";
import { printMessage } from "./print";
import { screenerCommands } from "./screener-commands";
import { aiCommands } from "./ai-commands";
import { pgpCommands } from "./pgp-commands";
import { source } from "./shortcuts";
import { app } from "./state/app.svelte";
import { compose } from "./state/compose.svelte";
import { keyOf, mail, parseKey } from "./state/mail.svelte";
import { updates } from "./state/updates.svelte";
import { labelSnoozeScheduleCommands } from "./palette-timed";
import type { FolderRole, Settings } from "./types";

const ROLE_ICONS: Record<FolderRole, Command["icon"]> = { inbox: Inbox, drafts: File, sent: Send, archive: Archive, junk: OctagonAlert, trash: Trash2, snoozed: AlarmClock };
const shell = isDesktop ? "desktop" : "web";

/** The state the availability rules (palette-rules.ts) look at. */
function context(): PaletteContext {
	const open = mail.message;
	return {
		view: app.view,
		composing: compose.visible,
		hasSource: !!source(),
		hasMessage: !!open,
		targets: mail.targets.map((k) => ({
			folder: parseKey(k).folder,
			// Flags of the row; `undefined` for rows not loaded yet.
			flags: mail.rows.get(k)?.flags ?? (open && keyOf(open.folder, open.uid) === k ? open.flags : undefined),
		})),
		junkFolder: mail.folderByRole("junk")?.path,
		theme: app.settings.theme,
		density: app.settings.density,
		layout: app.settings.layout,
		updatesSupported: updates.supported,
	};
}
const rule = (id: string) => ruleFor(id, context);

/** Puts the search box in front, optionally running a search for `text`. */
export async function searchMail(text?: string) {
	go("mail");
	if (compose.visible) compose.hide();
	// The palette's text is a search-box query, operators included.
	if (text !== undefined) mail.runQuery(text);
	else if (mail.open && app.settings.layout === "list") mail.closeMessage();
	await tick();
	window.dispatchEvent(new CustomEvent("lm:search"));
}

async function checkUpdates() {
	// A background check in flight would make this one return at once, with
	// nothing to show: wait for it (it gives up on its own after a while).
	const deadline = Date.now() + 45_000;
	while (updates.checking && Date.now() < deadline) await new Promise((resolve) => setTimeout(resolve, 100));
	if (updates.checking) {
		toast.error(t("updates.checkFailed"));
		return;
	}
	// Found and downloading (or installing): `check` shows the update instead of
	// checking again, and the error and "up to date" of earlier checks do not apply.
	if (updates.downloading || updates.installing) {
		await updates.check(true);
		return;
	}
	await updates.check(true);
	if (updates.upToDate) toast.success(t("updates.upToDate"));
	else if (updates.error) toast.error(updates.error);
}

function setting<K extends keyof Settings>(key: K, value: Settings[K]) {
	return () => app.saveSettings({ [key]: value } as Partial<Settings>);
}

const THEME_KEYWORDS = ["theme", "tema", "appearance", "aparência", "cor", "color"];
const LAYOUT_KEYWORDS = ["layout", "reading pane", "painel de leitura", "preview", "visualização"];
const DENSITY_KEYWORDS = ["density", "densidade", "spacing", "espaçamento"];

function staticCommands(): Command[] {
	return [
		// mail
		{
			id: "compose",
			group: "mail",
			label: () => t("action.compose"),
			keywords: ["new message", "nova mensagem", "write", "escrever", "compose"],
			hint: "C",
			icon: SquarePen,
			run: () => (compose.active ? compose.show() : compose.open("new")),
		},
		{ id: "search", group: "mail", label: () => t("palette.search"), keywords: ["find", "procurar", "buscar", "search"], hint: "/", icon: Search, run: () => searchMail() },
		{ id: "refresh", group: "mail", label: () => t("action.refresh"), keywords: ["reload", "recarregar", "sync", "sincronizar"], hint: isDesktop ? "F5" : undefined, icon: RefreshCw, run: () => mail.refresh() },

		// message
		{ id: "message.reply", group: "message", label: () => t("action.reply"), hint: "R", icon: Reply, ...rule("message.reply"), run: () => compose.open("reply", source()) },
		{ id: "message.replyAll", group: "message", label: () => t("action.replyAll"), hint: "A", icon: ReplyAll, ...rule("message.replyAll"), run: () => compose.open("replyAll", source()) },
		{ id: "message.forward", group: "message", label: () => t("action.forward"), hint: "F", icon: Forward, ...rule("message.forward"), run: () => compose.open("forward", source()) },
		{ id: "message.archive", group: "message", label: () => t("action.archive"), hint: "E", icon: Archive, ...rule("message.archive"), run: () => mail.archive() },
		{ id: "message.delete", group: "message", label: () => t("action.delete"), keywords: ["trash", "lixeira", "remove", "apagar"], hint: "Del", icon: Trash2, ...rule("message.delete"), run: () => mail.remove() },
		{ id: "message.junk", group: "message", label: () => t("action.junk"), keywords: ["spam", "junk", "lixo"], hint: "!", icon: OctagonAlert, ...rule("message.junk"), run: () => mail.junk(true) },
		{ id: "message.markRead", group: "message", label: () => t("action.markRead"), keywords: ["seen", "lida", "read"], hint: "Shift+I", icon: MailOpen, ...rule("message.markRead"), run: () => mail.setFlags(mail.targets, { seen: true }) },
		{ id: "message.markUnread", group: "message", label: () => t("action.markUnread"), keywords: ["unseen", "não lida", "unread"], hint: "Shift+U", icon: Mail, ...rule("message.markUnread"), run: () => mail.setFlags(mail.targets, { seen: false }) },
		{ id: "message.flag", group: "message", label: () => t("action.flag"), keywords: ["star", "estrela", "flag", "importante"], hint: "S", icon: Flag, ...rule("message.flag"), run: () => mail.setFlags(mail.targets, { flagged: true }) },
		{ id: "message.unflag", group: "message", label: () => t("action.unflag"), keywords: ["unstar", "flag"], hint: "S", icon: FlagOff, ...rule("message.unflag"), run: () => mail.setFlags(mail.targets, { flagged: false }) },
		{ id: "message.move", group: "message", label: () => t("action.moveTo"), keywords: ["folder", "pasta", "mover", "move"], hint: "V", icon: FolderInput, ...rule("message.move"), run: () => window.dispatchEvent(new CustomEvent("lm:move")) },
		{ id: "message.copy", group: "message", label: () => t("action.copyTo"), keywords: ["folder", "pasta", "copiar", "copy"], icon: Copy, ...rule("message.copy"), run: () => window.dispatchEvent(new CustomEvent("lm:move", { detail: { copy: true } })) },
		{ id: "message.print", group: "message", label: () => t("action.print"), keywords: ["print", "imprimir", "pdf"], icon: Printer, ...rule("message.print"), run: () => mail.message && printMessage(mail.message) },
		{ id: "message.source", group: "message", label: () => t("palette.viewSource"), keywords: ["source", "raw", "headers", "cabeçalhos", "eml", "mime"], icon: FileCode, ...rule("message.source"), run: () => mail.viewSource() },

		// go to
		{ id: "go.contacts", group: "go", label: () => t("palette.goContacts"), keywords: ["contacts", "contatos", "address book", "catálogo"], icon: UserRound, ...rule("go.contacts"), run: () => go("contacts") },

		// appearance
		...(["system", "light", "dark"] as const).map(
			(theme): Command => ({
				id: `theme.${theme}`,
				group: "view",
				label: () => t("palette.theme", { name: t(`settings.theme.${theme}`) }),
				keywords: [...THEME_KEYWORDS, theme === "dark" ? "dark mode" : theme === "light" ? "light mode" : "auto"],
				icon: theme === "system" ? Monitor : theme === "light" ? Sun : Moon,
				...rule(`theme.${theme}`),
				run: setting("theme", theme),
			}),
		),
		...(["compact", "comfortable"] as const).map(
			(density): Command => ({
				id: `density.${density}`,
				group: "view",
				label: () => t("palette.density", { name: t(`settings.density.${density}`) }),
				keywords: DENSITY_KEYWORDS,
				icon: density === "compact" ? Rows4 : Rows3,
				...rule(`density.${density}`),
				run: setting("density", density),
			}),
		),
		...(["columns", "rows", "list"] as const).map(
			(layout): Command => ({
				id: `layout.${layout}`,
				group: "view",
				label: () => t("palette.layout", { name: t(`settings.layout.${layout}`) }),
				keywords: LAYOUT_KEYWORDS,
				icon: layout === "columns" ? Columns2 : layout === "rows" ? Rows2 : Maximize2,
				...rule(`layout.${layout}`),
				run: setting("layout", layout),
			}),
		),

		// account and app
		{ id: "account.add", group: "account", label: () => t("account.add"), keywords: ["new account", "nova conta", "account", "conta"], icon: UserPlus, ...rule("account.add"), run: () => (app.editingAccount = null) },
		{ id: "account.signOut", group: "account", label: () => t("account.signOut"), keywords: ["log out", "logout", "sign out", "sair", "desconectar"], icon: LogOut, ...rule("account.signOut"), run: () => app.signOut() },
		{ id: "app.updates", group: "app", label: () => t("updates.check"), keywords: ["update", "atualização", "version", "versão"], icon: CircleArrowUp, ...rule("app.updates"), run: checkUpdates },
		{ id: "app.shortcuts", group: "app", label: () => t("shortcuts.title"), keywords: ["keyboard", "teclado", "keys", "teclas", "help", "ajuda"], hint: "?", icon: Keyboard, run: () => window.dispatchEvent(new CustomEvent("lm:shortcuts")) },
	];
}

/** One "go to" command per folder, nested ones included, with their unread count. */
function folderCommands(): Command[] {
	return mail.folders
		.filter((f) => f.selectable)
		.map((f) => ({
			id: `folder:${f.path}`,
			group: "folders",
			label: () => folderPathLabel(f, mail.folders),
			keywords: [f.displayPath, f.name, "folder", "pasta"],
			badge: () => f.unread || undefined,
			icon: (f.role && ROLE_ICONS[f.role]) || Folder,
			when: () => folderCommandApplies({ view: app.view, composing: compose.visible }, mail.folder, mail.searchEverywhere, f.path),
			run: () => {
				if (compose.visible) compose.hide();
				return mail.openFolder(f.path);
			},
		}));
}

/** "Move to <folder>" for every folder, found by typing (never in the full list). */
function moveCommands(): Command[] {
	return moveDestinations(context(), mail.folders).map((f) => ({
			id: `move:${f.path}`,
			group: "message",
			label: () => t("palette.moveToFolder", { folder: folderPathLabel(f, mail.folders) }),
			keywords: [f.displayPath, folderLabel(f), "move", "mover"],
			icon: FolderInput,
			searchOnly: true,
			run: () => mail.moveTo(f.path),
		}));
}

function settingsCommands(): Command[] {
	return settingsSections().map((section) => ({
		id: `settings:${section}`,
		group: "go",
		label: () => t("palette.goSettings", { section: settingsSectionLabel(section) }),
		keywords: ["settings", "configurações", "preferences", "preferências", "options", "opções"],
		icon: SETTINGS_ICONS[section],
		when: () => app.view !== "settings" || app.settingsSection !== section,
		run: () => openSettings(section),
	}));
}

/** Desktop: one command per other account. */
function accountCommands(): Command[] {
	return switchableAccounts(shell, app.accounts, app.account?.id).map((a) => ({
			id: `account:${a.id}`,
			group: "account",
			label: () => t("palette.switchAccount", { account: a.label || a.email }),
			keywords: [a.email, a.label, "account", "conta", "switch", "trocar"],
			icon: Users,
			run: () => switchAccount(a.id),
		}));
}

/** Groups the list by conversation, or ungroups it (the one that changes something). */
function conversationCommands(): Command[] {
	return [true, false].map(
		(on): Command => ({
			id: on ? "conversations.group" : "conversations.ungroup",
			group: "view",
			label: () => t(on ? "conversations.group" : "conversations.ungroup"),
			keywords: ["conversation", "conversa", "thread", "threads", "group", "agrupar", "list", "lista"],
			icon: MessagesSquare,
			when: () => app.settings.groupConversations !== on,
			run: () => mail.setGrouping(on),
		}),
	);
}

let registered = false;

/** Adds LowMail's commands and groups to the registry, once. */
export function registerBuiltinCommands() {
	if (registered) return;
	registered = true;
	const groups: [string, () => string][] = [
		["mail", () => t("palette.group.mail")],
		["message", () => t("palette.group.message")],
		["folders", () => t("palette.group.folders")],
		["go", () => t("palette.group.go")],
		["view", () => t("palette.group.view")],
		["account", () => t("palette.group.account")],
		["app", () => t("palette.group.app")],
	];
	groups.forEach(([id, label], order) => registry.defineGroup({ id, label, order: (order + 1) * 10 }));
	registry.register(staticCommands());
	registry.register(conversationCommands());
	registry.registerProvider("folders", folderCommands);
	registry.registerProvider("move", moveCommands);
	registry.registerProvider("settings", settingsCommands);
	registry.registerProvider("accounts", accountCommands);
	registry.registerProvider("screener", screenerCommands);
	registry.registerProvider("labels-snooze-schedule", labelSnoozeScheduleCommands);
	registry.registerProvider("ai", aiCommands);
	registry.registerProvider("pgp", pgpCommands);
}
