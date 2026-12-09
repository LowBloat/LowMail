<script lang="ts">
	// unified-followup: the account of a row of "All inboxes" / "All flagged":
	// its initials in the account's colour, its name on hover.
	import { unified } from "../../state/unified.svelte";

	let { account }: { account: string | undefined } = $props();

	const chip = $derived(unified.chip(account));
</script>

{#if chip}
	<span class="lm-label lm-account-chip" data-color={chip.color} title={chip.title} aria-label={chip.title} data-testid="account-chip">{chip.text}</span>
{/if}

<style>
	.lm-account-chip {
		flex-shrink: 0;
	}
</style>
