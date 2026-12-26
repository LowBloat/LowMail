<script lang="ts">
	/** Plain text with the web and e-mail addresses in it as links; with
	 * `only`, just the web links, to go under a field that holds the text. */
	import { splitLinks } from "../links";

	let { text, only = false }: { text: string; only?: boolean } = $props();

	const parts = $derived(splitLinks(text));
	const links = $derived([...new Map(parts.filter((p) => p.href && !/^mailto:/i.test(p.href)).map((p) => [p.href, p])).values()]);
</script>

<!-- The app opens the links (open-link.ts, from App.svelte). -->
{#snippet link(part: { text: string; href?: string })}
	<a class="lm-text-link" href={part.href} target="_blank" rel="noopener noreferrer">{part.text}</a>
{/snippet}

{#if only}
	{#if links.length}
		<ul class="lm-text-links">
			{#each links as part (part.href)}<li>{@render link(part)}</li>{/each}
		</ul>
	{/if}
{:else}
	{#each parts as part, i (i)}{#if part.href}{@render link(part)}{:else}{part.text}{/if}{/each}
{/if}

<style>
	.lm-text-link {
		color: var(--ca-brand-text);
		overflow-wrap: anywhere;
	}
	.lm-text-links {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-1);
		margin: 0;
		padding: 0;
		list-style: none;
		font-size: var(--ca-font-size-caption);
	}
</style>
