<script lang="ts">
	// unified-followup: "All inboxes" and "All flagged" above the folders, on
	// the desktop with two or more accounts (never on the web).
	import { Flag, Mails } from "@lucide/svelte";
	import { mail, type MergedView } from "../../state/mail.svelte";
	import { unified } from "../../state/unified.svelte";
	import { t } from "../../i18n/index.svelte";

	let { onnavigate }: { onnavigate?: () => void } = $props();

	function open(view: MergedView) {
		void unified.open(view);
		onnavigate?.();
	}
</script>

{#if unified.enabled}
	<ul class="lm-vfolder__list" aria-label={t("unified.group")} data-testid="unified-rows">
		<li>
			<button type="button" class="lm-vfolder" class:lm-vfolder--active={unified.showing("unified")} aria-current={unified.showing("unified") ? "page" : undefined} onclick={() => open("unified")}>
				<span class="lm-vfolder__twisty"></span>
				<Mails size={16} />
				<span class="lm-vfolder__name lm-ellipsis">{t("unified.inboxes")}</span>
				{#if mail.allUnread > 0}<span class="lm-vfolder__count">{mail.allUnread}</span>{/if}
			</button>
		</li>
		<li>
			<button type="button" class="lm-vfolder" class:lm-vfolder--active={unified.showing("flagged")} aria-current={unified.showing("flagged") ? "page" : undefined} onclick={() => open("flagged")}>
				<span class="lm-vfolder__twisty"></span>
				<Flag size={16} />
				<span class="lm-vfolder__name lm-ellipsis">{t("unified.flagged")}</span>
			</button>
		</li>
	</ul>
{/if}

<style>
	.lm-vfolder__list {
		list-style: none;
		margin: 0;
		padding: 0 0 var(--ca-space-2);
		border-bottom: 1px solid var(--ca-outline-subtle);
		margin-bottom: var(--ca-space-2);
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
