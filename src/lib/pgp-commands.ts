/** Palette commands of OpenPGP (state/pgp.svelte.ts). */
import { KeyRound, Lock, LockOpen } from "@lucide/svelte";
import type { Command } from "./commands";
import { t } from "./i18n/index.svelte";
import { openSettings } from "./navigation";
import { pgp } from "./state/pgp.svelte";

const KEYWORDS = ["openpgp", "pgp", "gpg", "gnupg", "encrypt", "criptografar", "sign", "assinar", "key", "chave"];

export function pgpCommands(): Command[] {
	return [
		{
			id: "pgp.unlock",
			group: "app",
			label: () => t("pgp.command.unlock"),
			keywords: [...KEYWORDS, "unlock", "desbloquear", "passphrase", "senha"],
			icon: LockOpen,
			when: () => pgp.hasKey && !pgp.anyUnlocked,
			run: async () => {
				if (await pgp.askUnlock()) await pgp.load();
			},
		},
		{
			id: "pgp.lock",
			group: "app",
			label: () => t("pgp.command.lock"),
			keywords: [...KEYWORDS, "lock", "bloquear"],
			icon: Lock,
			when: () => pgp.anyUnlocked,
			run: () => pgp.lock(),
		},
		{
			id: "pgp.settings",
			group: "go",
			label: () => t("pgp.command.settings"),
			keywords: KEYWORDS,
			icon: KeyRound,
			searchOnly: true,
			run: () => openSettings("openpgp"),
		},
	];
}
