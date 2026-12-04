/** Palette commands of the AI assistant (state/ai.svelte.ts). Each opens
 * the place where the request is made and its answer reviewed; its
 * Settings page comes with the other pages' commands. */
import { Sparkles } from "@lucide/svelte";
import { tick } from "svelte";
import type { Command } from "./commands";
import { t } from "./i18n/index.svelte";
import { ai } from "./state/ai.svelte";
import { app } from "./state/app.svelte";
import { compose } from "./state/compose.svelte";
import { mail } from "./state/mail.svelte";
import type { MessageRef } from "./types";

const KEYWORDS = ["ai", "ia", "assistant", "assistente", "claude", "llm"];

const send = (name: string, detail?: unknown) => window.dispatchEvent(new CustomEvent(name, { detail }));
/** Opens a reply to the message and the AI dialog that drafts it. */
export async function draftReplyTo(ref: MessageRef) {
	await compose.open("reply", ref);
	if (!compose.visible || !compose.draft) return;
	await tick();
	send("lm:ai-draft");
}

const reading = () => ai.enabled && app.view === "mail" && !!mail.message && !compose.visible;

export function aiCommands(): Command[] {
	return [
		{
			id: "ai.summarize",
			group: "message",
			label: () => t("ai.summarize"),
			keywords: [...KEYWORDS, "summary", "resumo", "resumir", "tldr"],
			icon: Sparkles,
			when: reading,
			run: () => send("lm:ai-summarize", { thread: false }),
		},
		{
			id: "ai.summarizeThread",
			group: "message",
			label: () => t("ai.summarizeThread"),
			keywords: [...KEYWORDS, "summary", "resumo", "resumir", "conversation", "conversa", "thread"],
			icon: Sparkles,
			when: reading,
			run: () => send("lm:ai-summarize", { thread: true }),
		},
		{
			id: "ai.draftReply",
			group: "message",
			label: () => t("ai.draftReply"),
			keywords: [...KEYWORDS, "reply", "responder", "resposta", "draft", "rascunho", "write", "escrever"],
			icon: Sparkles,
			when: () => ai.enabled && ((compose.visible && !!compose.draft) || (app.view === "mail" && !!mail.message)),
			run: async () => {
				if (compose.visible && compose.draft) return send("lm:ai-draft");
				const m = mail.message;
				if (m) await draftReplyTo({ folder: m.folder, uid: m.uid });
			},
		},
		{
			id: "ai.rewrite",
			group: "message",
			label: () => t("ai.rewriteCommand"),
			keywords: [...KEYWORDS, "rewrite", "reescrever", "formal", "shorter", "curto", "grammar", "gramática"],
			icon: Sparkles,
			when: () => ai.enabled && compose.visible && !!compose.draft,
			run: () => send("lm:ai-rewrite"),
		},
		{
			id: "ai.search",
			group: "mail",
			label: () => t("ai.searchCommand"),
			keywords: [...KEYWORDS, "search", "buscar", "pesquisar", "find", "encontrar"],
			icon: Sparkles,
			when: () => ai.enabled && app.view === "mail" && !compose.visible,
			run: () => send("lm:ai-search"),
		},
	];
}
