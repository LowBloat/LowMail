/** Palette commands of the screener (state/screener.svelte.ts). */
import { UserRoundCheck, UserRoundSearch, UserRoundX } from "@lucide/svelte";
import type { Command } from "./commands";
import { t } from "./i18n/index.svelte";
import { go, openSettings } from "./navigation";
import { app } from "./state/app.svelte";
import { compose } from "./state/compose.svelte";
import { mail } from "./state/mail.svelte";
import { screener } from "./state/screener.svelte";

const KEYWORDS = ["screener", "triagem", "new senders", "novos remetentes", "unknown", "desconhecidos", "block", "bloquear"];

export function screenerCommands(): Command[] {
	return [
		{
			id: "screener.open",
			group: "mail",
			label: () => t("screener.open"),
			keywords: KEYWORDS,
			badge: () => screener.waiting || undefined,
			icon: UserRoundSearch,
			when: () => !!screener.folder && !(app.view === "mail" && screener.showing),
			run: () => {
				if (compose.visible) compose.hide();
				go("mail");
				return mail.openFolder(screener.folder!);
			},
		},
		{
			id: "screener.enable",
			group: "mail",
			label: () => t("screener.enableCommand"),
			keywords: KEYWORDS,
			icon: UserRoundCheck,
			when: () => !!screener.settings && !screener.enabled,
			run: () => screener.setEnabled(true),
		},
		{
			id: "screener.disable",
			group: "mail",
			label: () => t("screener.disableCommand"),
			keywords: KEYWORDS,
			icon: UserRoundX,
			when: () => screener.enabled,
			run: () => screener.setEnabled(false),
		},
		{
			id: "screener.settings",
			group: "go",
			label: () => t("screener.manageCommand"),
			keywords: [...KEYWORDS, "allowed", "permitidos", "blocked", "bloqueados"],
			icon: UserRoundSearch,
			searchOnly: true,
			run: () => openSettings("reading"),
		},
	];
}
