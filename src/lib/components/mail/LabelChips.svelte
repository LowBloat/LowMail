<script lang="ts">
	// labels-snooze-schedule: the labels of a message as coloured chips.
	import { labels } from "../../state/labels.svelte";

	// `account`: a row of another account (unified-followup) shows its labels.
	let { keywords, max = Infinity, account }: { keywords: string[] | undefined; max?: number; account?: string } = $props();

	const list = $derived(labels.of(keywords, account));
</script>

{#if list.length}
	<span class="lm-labels">
		{#each list.slice(0, max) as l (l.id)}
			<span class="lm-label" data-color={l.color} title={l.name}>{l.name}</span>
		{/each}
		{#if list.length > max}<span class="lm-label" title={list.slice(max).map((l) => l.name).join(", ")}>+{list.length - max}</span>{/if}
	</span>
{/if}

<style>
	.lm-labels {
		display: inline-flex;
		align-items: center;
		gap: var(--ca-space-1);
		min-width: 0;
		overflow: hidden;
		flex-shrink: 1;
	}
</style>
