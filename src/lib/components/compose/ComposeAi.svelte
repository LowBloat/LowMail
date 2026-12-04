<script lang="ts">
	import { Alert, Button, Dialog, Row, SegmentedControl, Spinner, TextArea } from "@codeatlasdev/ui";
	import { Sparkles } from "@lucide/svelte";
	import { onDestroy } from "svelte";
	import { ownPlainText, plainAnswer, splice, type RewriteStyle } from "../../ai";
	import { SIGNATURE_CLASS } from "../../editor/html";
	import { t } from "../../i18n/index.svelte";
	import { ai, type AiRun } from "../../state/ai.svelte";
	import { compose } from "../../state/compose.svelte";
	import type Editor from "./Editor.svelte";

	/** The rich-text editor, or the plain-text area when the draft is plain. */
	let { editor, plain }: { editor: Editor | undefined; plain: HTMLTextAreaElement | undefined } = $props();

	type Mode = "draft" | "rewrite";
	let open = $state(false);
	let mode = $state<Mode>("draft");
	let instruction = $state("");
	let style = $state<RewriteStyle>("shorter");
	/** The text to rewrite and where it is (editor positions or text offsets). */
	let selection = $state<{ text: string; from: number; to: number } | null>(null);
	let run = $state<AiRun | null>(null);

	const answer = $derived(run ? plainAnswer(run.text) : "");

	/** The words the user wrote in the HTML body: no quote, no signature. */
	function ownHtmlText(html: string): string {
		const doc = new DOMParser().parseFromString(html, "text/html");
		doc.querySelectorAll(`blockquote, .lm-quote-header, .lm-forward, .${SIGNATURE_CLASS}`).forEach((el) => el.remove());
		doc.querySelectorAll("br").forEach((br) => br.replaceWith("\n"));
		doc.querySelectorAll("p, div, li, h1, h2, h3, h4, h5, h6, pre").forEach((el) => el.append("\n\n"));
		return (doc.body.textContent ?? "").replace(/\n{3,}/g, "\n\n").trim();
	}

	function currentText(): string {
		const d = compose.draft;
		if (!d) return "";
		return d.html !== null ? ownHtmlText(d.html) : ownPlainText(d.text);
	}

	function takeSelection() {
		if (compose.draft?.html !== null) return editor?.selectedText() ?? null;
		if (!plain || plain.selectionStart === plain.selectionEnd) return null;
		const text = plain.value.slice(plain.selectionStart, plain.selectionEnd);
		return text.trim() ? { text, from: plain.selectionStart, to: plain.selectionEnd } : null;
	}

	function show(next: Mode) {
		if (!ai.enabled || !compose.draft) return;
		stop();
		mode = next;
		selection = next === "rewrite" ? takeSelection() : null;
		open = true;
	}

	function generate() {
		const d = compose.draft;
		if (!d) return;
		run?.cancel();
		if (mode === "draft") {
			if (!instruction.trim()) return;
			run = ai.run({ task: "draft", source: d.mode === "reply" || d.mode === "replyAll" ? d.source : null, instruction: instruction.trim(), draft: currentText(), subject: d.subject });
		} else if (selection) {
			run = ai.run({ task: "rewrite", text: selection.text, style });
		}
	}

	function stop() {
		run?.cancel();
		run = null;
	}

	/** Puts the answer in the message, for the user to review; never sends. */
	function insert() {
		const d = compose.draft;
		const text = answer;
		if (!d || !text) return;
		const range = mode === "rewrite" ? (selection ?? undefined) : undefined;
		if (d.html !== null) editor?.insertPlainText(text, range);
		else {
			const from = range ? range.from : (plain?.selectionStart ?? 0);
			const to = range ? range.to : (plain?.selectionEnd ?? from);
			d.text = splice(d.text, from, to, text);
		}
		close();
	}

	function close() {
		stop();
		open = false;
		instruction = "";
		selection = null;
	}

	$effect(() => {
		const onDraft = () => show("draft");
		const onRewrite = () => show("rewrite");
		window.addEventListener("lm:ai-draft", onDraft);
		window.addEventListener("lm:ai-rewrite", onRewrite);
		return () => {
			window.removeEventListener("lm:ai-draft", onDraft);
			window.removeEventListener("lm:ai-rewrite", onRewrite);
		};
	});

	onDestroy(() => run?.cancel());

	const styles = $derived([
		{ value: "shorter", label: t("ai.style.shorter") },
		{ value: "formal", label: t("ai.style.formal") },
		{ value: "friendly", label: t("ai.style.friendly") },
		{ value: "grammar", label: t("ai.style.grammar") },
	]);
	const isReply = $derived(compose.draft?.mode === "reply" || compose.draft?.mode === "replyAll");
</script>

{#if open}
	<Dialog open title={t(mode === "draft" ? (isReply ? "ai.draftReply" : "ai.draftNew") : "ai.rewrite")} size="md" onOpenChange={(o) => !o && close()}>
		<div class="lm-ai-compose">
			{#if mode === "draft"}
				<TextArea
					label={t("ai.instruction")}
					placeholder={t(isReply ? "ai.instructionReplyHint" : "ai.instructionHint")}
					rows={3}
					maxlength={2000}
					bind:value={instruction}
					onkeydown={(e: KeyboardEvent) => {
						if ((e.ctrlKey || e.metaKey) && e.key === "Enter") {
							e.preventDefault();
							generate();
						}
					}}
				/>
			{:else if selection}
				<SegmentedControl size="sm" value={style} items={styles} onchange={(v) => (style = v as RewriteStyle)} aria-label={t("ai.style")} />
				<blockquote class="lm-ai-compose__source">{selection.text}</blockquote>
			{:else}
				<Alert severity="info">{t("ai.selectFirst")}</Alert>
			{/if}

			{#if run}
				<div class="lm-ai-compose__answer" aria-live="polite" aria-busy={run.running} data-testid="ai-answer">
					{#if run.running && !answer}<Spinner size={16} label={t("ai.working")} />{/if}
					{answer}
				</div>
				{#if run.inputCut}<p class="lm-hint">{t("ai.inputCut")}</p>{/if}
				{#if run.cut}<p class="lm-hint">{t("ai.outputCut")}</p>{/if}
				{#if run.error}<Alert severity="error" title={run.error}>{run.detail}</Alert>{/if}
			{/if}
			<p class="lm-hint"><Sparkles size={13} aria-hidden="true" /> {t("ai.reviewNote")}</p>
		</div>
		{#snippet actions()}
			<Row gap={8} justify="flex-end" wrap>
				<Button variant="ghost" onclick={close}>{t("action.cancel")}</Button>
				{#if run?.running}
					<Button variant="outlined" onclick={stop}>{t("ai.stop")}</Button>
				{:else}
					<Button variant={answer ? "outlined" : "filled"} disabled={mode === "draft" ? !instruction.trim() : !selection} onclick={generate}>
						{run ? t("ai.again") : t(mode === "draft" ? "ai.generate" : "ai.rewriteAction")}
					</Button>
				{/if}
				{#if answer && run?.done && !run.error}
					<Button variant="filled" onclick={insert}>{t(mode === "draft" ? "ai.insert" : "ai.replace")}</Button>
				{/if}
			</Row>
		{/snippet}
	</Dialog>
{/if}

<style>
	.lm-ai-compose {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-3);
	}
	.lm-ai-compose__source {
		margin: 0;
		padding: var(--ca-space-2) var(--ca-space-3);
		border-left: var(--ca-space-0-5) solid var(--ca-outline-strong);
		color: var(--ca-text-secondary);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		max-height: 30vh;
		overflow: auto;
	}
	.lm-ai-compose__answer {
		padding: var(--ca-space-2-5) var(--ca-space-3);
		border: 1px solid var(--ca-outline-subtle);
		background: var(--ca-surface-sunken);
		color: var(--ca-text-primary);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		max-height: 40vh;
		overflow: auto;
	}
	.lm-ai-compose .lm-hint {
		margin: 0;
	}
</style>
