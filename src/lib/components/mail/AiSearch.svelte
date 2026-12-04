<script lang="ts">
	import { Alert, Button, Dialog, Row, Spinner, TextField } from "@codeatlasdev/ui";
	import { onDestroy } from "svelte";
	import { searchFromAnswer, today } from "../../ai";
	import { t } from "../../i18n/index.svelte";
	import { ai, type AiRun } from "../../state/ai.svelte";
	import { labels } from "../../state/labels.svelte";
	import { mail } from "../../state/mail.svelte";

	/** Gets the search the model wrote: it goes in the box, not run. */
	let { onresult }: { onresult: (query: string) => void } = $props();

	let open = $state(false);
	let request = $state("");
	let run = $state<AiRun | null>(null);

	export function show() {
		if (!ai.enabled) return;
		open = true;
	}

	function generate(e?: Event) {
		e?.preventDefault();
		if (!request.trim()) return;
		run?.cancel();
		const r = ai.run({
			task: "search",
			request: request.trim(),
			today: today(),
			folders: mail.folders.filter((f) => f.selectable).map((f) => f.role ?? f.displayPath),
			labels: labels.list.map((l) => l.name),
		});
		run = r;
		// The query goes in the box once complete, for the user to run or edit.
		void r.finished.then(() => {
			if (run !== r || r.error) return;
			const q = searchFromAnswer(r.text);
			if (!q) return;
			onresult(q);
			close();
		});
	}

	function close() {
		run?.cancel();
		run = null;
		open = false;
		request = "";
	}

	$effect(() => {
		window.addEventListener("lm:ai-search", show);
		return () => window.removeEventListener("lm:ai-search", show);
	});

	onDestroy(() => run?.cancel());
</script>

{#if open}
	<Dialog open title={t("ai.searchTitle")} size="sm" onOpenChange={(o) => !o && close()}>
		<form class="lm-ai-search" onsubmit={generate}>
			<TextField label={t("ai.searchRequest")} placeholder={t("ai.searchHint")} maxlength={2000} autocomplete="off" bind:value={request} />
			{#if run?.running}<Spinner size={16} label={t("ai.working")} />{/if}
			{#if run?.error}<Alert severity="error" title={run.error}>{run.detail}</Alert>{/if}
			{#if run?.done && !run.error && !searchFromAnswer(run.text)}<p class="lm-hint">{t("ai.searchNone")}</p>{/if}
			<p class="lm-hint">{t("ai.searchNote")}</p>
		</form>
		{#snippet actions()}
			<Row gap={8} justify="flex-end">
				<Button variant="ghost" onclick={close}>{t("action.cancel")}</Button>
				<Button variant="filled" loading={run?.running} disabled={!request.trim()} onclick={() => generate()}>{t("ai.searchAction")}</Button>
			</Row>
		{/snippet}
	</Dialog>
{/if}

<style>
	.lm-ai-search {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-3);
	}
	.lm-ai-search .lm-hint {
		margin: 0;
	}
</style>
