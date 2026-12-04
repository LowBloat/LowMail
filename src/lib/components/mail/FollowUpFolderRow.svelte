<script lang="ts">
	// unified-followup: the "Follow up" entry of the folder list, with the
	// count of reminders due (not an IMAP folder: LowMail keeps the reminders).
	import { MailQuestionMark } from "@lucide/svelte";
	import { followups } from "../../state/followups.svelte";
	import { t } from "../../i18n/index.svelte";

	let { onnavigate }: { onnavigate?: () => void } = $props();

	function open() {
		void followups.open();
		onnavigate?.();
	}
</script>

{#if followups.list.length > 0 || followups.showing}
	<ul class="lm-vfolder__list">
		<li>
			<button type="button" class="lm-vfolder" class:lm-vfolder--active={followups.showing} aria-current={followups.showing ? "page" : undefined} onclick={open} data-testid="followup-folder">
				<span class="lm-vfolder__twisty"></span>
				<MailQuestionMark size={16} />
				<span class="lm-vfolder__name lm-ellipsis">{t("followup.title")}</span>
				{#if followups.due > 0}<span class="lm-vfolder__count">{followups.due}</span>{/if}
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
		color: var(--ca-text-primary);
		font-weight: 600;
	}
</style>
