<script lang="ts">
	// labels-snooze-schedule: "snoozed until" in the Snoozed folder, "back
	// from snooze" on a message that came back, while it is unread.
	import { AlarmClock } from "@lucide/svelte";
	import { t } from "../../i18n/index.svelte";
	import { whenText } from "../../format";
	import type { MessageSummary } from "../../types";

	let { message, long = false }: { message: Pick<MessageSummary, "snooze" | "flags">; long?: boolean } = $props();

	const s = $derived(message.snooze);
	const text = $derived(!s ? "" : s.back ? (message.flags.seen ? "" : t("snooze.back")) : t("snooze.until", { when: whenText(s.until) }));
</script>

{#if text}
	<span class="lm-snooze-hint" class:lm-snooze-hint--back={s?.back} title={text}>
		<AlarmClock size={13} />
		{#if long || s?.back}<span class="lm-ellipsis">{text}</span>{:else}<span class="lm-ellipsis">{whenText(s!.until)}</span>{/if}
	</span>
{/if}

<style>
	.lm-snooze-hint {
		display: inline-flex;
		align-items: center;
		gap: var(--ca-space-1);
		flex-shrink: 0;
		max-width: var(--lm-folder-tag-w);
		font-size: var(--ca-font-size-caption);
		color: var(--ca-text-secondary);
		white-space: nowrap;
	}
	.lm-snooze-hint--back {
		color: var(--ca-text-primary);
		font-weight: 600;
	}
</style>
