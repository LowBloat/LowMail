/**
 * Moving between screens and accounts, shared by the rail, the menus and the
 * command palette.
 */
import { toast } from "@codeatlasdev/ui";
import { BookOpen, CalendarSync, Filter, Folder, Info, KeyRound, PenLine, Plane, Settings, Sparkles, UserRound, Users } from "@lucide/svelte";
import { isDesktop } from "./api";
import { errorText, t } from "./i18n/index.svelte";
import { ai } from "./state/ai.svelte";
import { app, type SettingsSection, type View } from "./state/app.svelte";
import { compose } from "./state/compose.svelte";
import { dav } from "./state/dav.svelte";
import { mail } from "./state/mail.svelte";

/** Shows a screen; leaving the mail screen hides the message being written. */
export function go(view: View) {
	app.view = view;
	if (view !== "mail") compose.hide();
}

export function openSettings(section: SettingsSection) {
	app.settingsSection = section;
	go("settings");
}

/** The Settings pages this account and shell have, in order. */
export function settingsSections(): SettingsSection[] {
	return [
		"general",
		"reading",
		"composing",
		"identities",
		"openpgp",
		"folders",
		...(app.account?.filters ? (["filters", "vacation"] as const) : []),
		...(isDesktop ? (["accounts"] as const) : []),
		...(ai.available ? (["ai"] as const) : []),
		...(dav.available ? (["calendars"] as const) : []),
		"about",
	];
}

export function settingsSectionLabel(section: SettingsSection): string {
	const labels: Record<SettingsSection, string> = {
		general: t("settings.general"),
		reading: t("settings.reading"),
		composing: t("settings.composing"),
		identities: t("settings.identities"),
		openpgp: t("pgp.title"),
		folders: t("settings.folders"),
		filters: t("settings.filters"),
		vacation: t("settings.vacation"),
		accounts: t("settings.accounts"),
		ai: t("ai.settings"),
		calendars: t("dav.settings"),
		about: t("settings.about"),
	};
	return labels[section];
}

export const SETTINGS_ICONS: Record<SettingsSection, typeof Settings> = {
	general: Settings,
	reading: BookOpen,
	composing: PenLine,
	identities: UserRound,
	openpgp: KeyRound,
	folders: Folder,
	filters: Filter,
	vacation: Plane,
	accounts: Users,
	ai: Sparkles,
	calendars: CalendarSync,
	about: Info,
};

/** Desktop: opens another account, after asking about a message being written. */
export async function switchAccount(id: string) {
	if (id === app.account?.id) return;
	if (compose.active && !(await compose.closeAsking())) return;
	mail.stop();
	try {
		await app.openAccount(id);
	} catch (e) {
		toast.error(errorText(e));
	}
}
