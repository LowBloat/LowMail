<script lang="ts">
	// labels-snooze-schedule: the "Scheduled" entry of the folder list (not an
	// IMAP folder: the messages wait in LowMail until they are sent).
	import { CalendarClock } from "@lucide/svelte";
	import { scheduled } from "../../state/scheduled.svelte";
	import { t } from "../../i18n/index.svelte";

	let { onnavigate }: { onnavigate?: () => void } = $props();

	function open() {
		scheduled.open();
		onnavigate?.();
	}
</script>

{#if scheduled.count > 0 || scheduled.showing}
	<ul class="lm-vfolder__list">
		<li>
			<button type="button" class="lm-vfolder" class:lm-vfolder--active={scheduled.showing} aria-current={scheduled.showing ? "page" : undefined} onclick={open}>
				<span class="lm-vfolder__twisty"></span>
				<CalendarClock size={16} />
				<span class="lm-vfolder__name lm-ellipsis">{t("scheduled.title")}</span>
				{#if scheduled.count > 0}<span class="lm-vfolder__count">{scheduled.count}</span>{/if}
			</button>
		</li>
	</ul>
{/if}

<style>
	.lm-vfolder__list {
		list-style: none;
		margin: 0;
		padding: 0 0 var(--ca-space-2);
	}
	.lm-vfolder {
		width: 100%;
		display: flex;
		align-items: center;
		gap: var(--ca-space-2-5);
		height: var(--lm-nav-row);
		padding: 0 var(--ca-space-3-5) 0 var(--ca-space-2);
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.lm-vfolder:hover {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-vfolder--active {
		background: var(--ca-surface-base);
		color: var(--ca-text-primary);
		font-weight: 600;
		box-shadow: inset var(--lm-accent) 0 0 var(--lm-signal);
	}
	.lm-vfolder__twisty {
		width: var(--lm-icon);
		flex-shrink: 0;
	}
	.lm-vfolder__name {
		flex: 1;
	}
	.lm-vfolder__count {
		font-size: var(--ca-font-size-body2);
		font-variant-numeric: tabular-nums;
		color: var(--ca-text-secondary);
	}
</style>
