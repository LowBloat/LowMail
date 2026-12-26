<script lang="ts" module>
	export interface SummaryTarget {
		folder: string;
		uid: number;
	}
</script>

<script lang="ts">
	import { Alert, IconButton, Spinner, Tooltip, copyToClipboard, toast } from "@codeatlasdev/ui";
	import { Copy, Sparkles, Square, X } from "@lucide/svelte";
	import { onDestroy, untrack } from "svelte";
	import { blocks } from "../../ai";
	import { i18n, t } from "../../i18n/index.svelte";
	import { ai, type AiRun } from "../../state/ai.svelte";

	/** The message shown; a summary of another message goes away with it. */
	let { target }: { target: SummaryTarget | null } = $props();

	let run = $state<AiRun | null>(null);
	let thread = $state(false);
	let shownFor = "";

	const key = $derived(target ? `${target.folder}:${target.uid}` : "");
	$effect(() => {
		if (key !== shownFor) untrack(close);
	});

	/** Summarizes the shown message, or its whole conversation. */
	export function start(conversation: boolean) {
		if (!target || !ai.enabled) return;
		run?.cancel();
		thread = conversation;
		shownFor = key;
		run = ai.run({ task: "summarize", folder: target.folder, uid: target.uid, thread: conversation, language: i18n.lang });
	}

	function close() {
		run?.cancel();
		run = null;
		shownFor = "";
	}

	function copy() {
		if (!run?.text) return;
		void copyToClipboard(run.text.trim()).then((ok) => ok && toast.success(t("ai.copied")));
	}

	onDestroy(() => run?.cancel());

	$effect(() => {
		const onAsk = (e: Event) => start(!!(e as CustomEvent<{ thread?: boolean } | undefined>).detail?.thread);
		window.addEventListener("lm:ai-summarize", onAsk);
		return () => window.removeEventListener("lm:ai-summarize", onAsk);
	});

	const shown = $derived(run ? blocks(run.text) : []);
</script>

{#if run}
	<section class="lm-ai-summary" aria-label={t(thread ? "ai.summaryThread" : "ai.summary")} aria-busy={run.running}>
		<header>
			<Sparkles size={15} aria-hidden="true" />
			<strong>{t(thread ? "ai.summaryThread" : "ai.summary")}</strong>
			{#if run.running}<Spinner size={14} label={t("ai.working")} />{/if}
			<span class="lm-spacer"></span>
			{#if run.running}
				<Tooltip content={t("ai.stop")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("ai.stop")} onclick={() => run?.cancel()}><Square size={14} /></IconButton>{/snippet}</Tooltip>
			{:else if run.text}
				<Tooltip content={t("ai.copy")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("ai.copy")} onclick={copy}><Copy size={14} /></IconButton>{/snippet}</Tooltip>
			{/if}
			<Tooltip content={t("ai.close")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("ai.close")} onclick={close}><X size={14} /></IconButton>{/snippet}</Tooltip>
		</header>
		<!-- The model's text is untrusted: text nodes only, never HTML. -->
		<div class="lm-ai-summary__body" data-testid="ai-summary">
			{#each shown as b, i (i)}
				{#if b.kind === "heading"}
					<p class="lm-ai-summary__heading">{#each b.spans as s, j (j)}{s.text}{/each}</p>
				{:else if b.kind === "bullet"}
					<p class="lm-ai-summary__bullet">{#each b.spans as s, j (j)}{#if s.bold}<strong>{s.text}</strong>{:else}{s.text}{/if}{/each}</p>
				{:else}
					<p>{#each b.spans as s, j (j)}{#if s.bold}<strong>{s.text}</strong>{:else}{s.text}{/if}{/each}</p>
				{/if}
			{/each}
		</div>
		{#if run.inputCut}<p class="lm-hint">{t("ai.inputCut")}</p>{/if}
		{#if run.cut}<p class="lm-hint">{t("ai.outputCut")}</p>{/if}
		{#if run.error}
			<Alert severity="error" title={run.error}>{run.detail}</Alert>
		{:else if run.done && !run.text}
			<p class="lm-hint">{t("ai.stopped")}</p>
		{/if}
		<p class="lm-hint">{t("ai.disclaimer")}</p>
	</section>
{/if}

<style>
	.lm-ai-summary {
		margin: 0 0 var(--ca-space-3);
		padding: var(--ca-space-2-5) var(--ca-space-3-5);
		border: 1px solid var(--ca-edge-surface);
		background: var(--ca-surface-sunken);
	}
	.lm-ai-summary header {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2);
		color: var(--ca-text-secondary);
	}
	.lm-ai-summary__body {
		color: var(--ca-text-primary);
		overflow-wrap: anywhere;
	}
	.lm-ai-summary__body p {
		margin: var(--ca-space-1) 0;
	}
	.lm-ai-summary__heading {
		font-weight: 600;
	}
	.lm-ai-summary__bullet {
		padding-inline-start: var(--ca-space-4);
		text-indent: calc(-1 * var(--ca-space-3));
	}
	.lm-ai-summary__bullet::before {
		content: "•";
		display: inline-block;
		width: var(--ca-space-3);
		text-indent: 0;
	}
	.lm-ai-summary .lm-hint {
		margin: var(--ca-space-1) 0 0;
	}
</style>
