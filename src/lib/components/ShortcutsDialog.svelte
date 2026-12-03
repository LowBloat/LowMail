<script lang="ts">
	import { Dialog } from "@codeatlasdev/ui";
	import { EDITOR_SHORTCUTS, SHORTCUTS, type ShortcutHelp } from "../shortcuts";
	import { shortcutLabel } from "../app-menu";
	import { t } from "../i18n/index.svelte";

	let { open = $bindable(false) }: { open?: boolean } = $props();
</script>

{#snippet keys(list: ShortcutHelp[])}
	<dl class="lm-keys">
		{#each list as s (s.label)}
			<dt>
				{#each s.keys as key, i (key)}{#if i > 0}<span class="lm-hint"> / </span>{/if}<kbd>{shortcutLabel(key)}</kbd>{/each}
			</dt>
			<dd>{t(s.label)}</dd>
		{/each}
	</dl>
{/snippet}

<Dialog bind:open title={t("shortcuts.title")} size="md">
	{@render keys(SHORTCUTS)}
	<h3 class="lm-keys__title">{t("shortcuts.editorTitle")}</h3>
	{@render keys(EDITOR_SHORTCUTS)}
</Dialog>

<style>
	.lm-keys {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: var(--ca-space-2) var(--ca-space-6);
		margin: 0;
	}
	.lm-keys__title {
		margin: var(--ca-space-6) 0 var(--ca-space-3-5);
		font-size: var(--ca-font-size-button);
		font-weight: 600;
		color: var(--ca-text-secondary);
	}
	dt {
		text-align: right;
		white-space: nowrap;
	}
	dd {
		margin: 0;
	}
</style>
