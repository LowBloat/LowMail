<script lang="ts">
	import { Dialog } from "@codeatlasdev/ui";
	import { SHORTCUTS } from "../shortcuts";
	import { shortcutLabel } from "../app-menu";
	import { t } from "../i18n/index.svelte";

	let { open = $bindable(false) }: { open?: boolean } = $props();
</script>

<Dialog bind:open title={t("shortcuts.title")} size="md">
	<dl class="lm-keys">
		{#each SHORTCUTS as s (s.label)}
			<dt>
				{#each s.keys as key, i (key)}{#if i > 0}<span class="lm-hint"> / </span>{/if}<kbd>{shortcutLabel(key)}</kbd>{/each}
			</dt>
			<dd>{t(s.label)}</dd>
		{/each}
	</dl>
</Dialog>

<style>
	.lm-keys {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: var(--ca-space-2) var(--ca-space-6);
		margin: 0;
	}
	dt {
		text-align: right;
		white-space: nowrap;
	}
	dd {
		margin: 0;
	}
</style>
