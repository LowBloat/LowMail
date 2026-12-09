<script lang="ts">
	import { Button, Progress } from "@codeatlasdev/ui";
	import { Send, X } from "@lucide/svelte";
	import { outbox } from "../../state/outbox.svelte";
	import { t } from "../../i18n/index.svelte";

	const held = $derived(outbox.current);
	const left = $derived(held ? outbox.secondsLeft(held) : 0);
	const subject = $derived(held?.subject.trim() || t("message.noSubject"));
	// Read once per message and state, not every second: the visible countdown is hidden from screen readers.
	const announcement = $derived(
		!held ? "" : held.status === "waiting" ? t("outbox.announce", { n: Math.round(held.totalMs / 1000), subject }) : held.status === "sending" ? t("outbox.sendingNow") : "",
	);
</script>

<div class="ca-sr-only" role="status" aria-live="polite">{announcement}</div>
{#if held}
	<section class="lm-snackbar" aria-label={t("outbox.label")}>
		<div class="lm-snackbar__row" aria-hidden="true">
			<Send size={16} />
			<div class="lm-snackbar__text">
				<span class="lm-snackbar__title">
					{#if held.status === "waiting"}
						{t("outbox.sendingIn", { n: left })}
					{:else if held.status === "undoing"}
						{t("outbox.undoing")}
					{:else}
						{t("outbox.sendingNow")}
					{/if}
					{#if outbox.others > 0}
						<span class="lm-snackbar__more">{t("outbox.more", { n: outbox.others })}</span>
					{/if}
				</span>
				<span class="lm-snackbar__subject">{subject}</span>
			</div>
		</div>
		{#if held.status === "waiting" || held.status === "undoing"}
			<Button size="sm" variant="ghost" loading={held.status === "undoing"} aria-keyshortcuts="Z" onclick={() => void outbox.undo(held.id)}>{t("outbox.undo")}</Button>
		{/if}
		<button type="button" class="lm-snackbar__close" aria-label={t("outbox.hide")} onclick={() => outbox.hide(held.id)}>
			<X size={14} />
		</button>
		<div class="lm-snackbar__bar" aria-hidden="true">
			<Progress size="sm" value={held.status === "waiting" ? outbox.progress(held) * 100 : 100} indeterminate={held.status === "sending"} />
		</div>
	</section>
{/if}

<style>
	.lm-snackbar {
		position: fixed;
		left: calc(var(--lm-rail-w) + var(--ca-space-4));
		bottom: var(--ca-space-6);
		z-index: var(--ca-z-snackbar);
		display: flex;
		align-items: center;
		gap: var(--ca-space-3);
		width: min(var(--lm-snackbar-w), calc(100vw - var(--lm-rail-w) - var(--ca-space-8)));
		padding: var(--ca-space-3) var(--ca-space-3) var(--ca-space-4) var(--ca-space-4);
		border: 1px solid var(--ca-outline-default);
		background: var(--ca-surface-raised);
		color: var(--ca-text-primary);
		font-size: var(--ca-font-size-body2);
	}
	.lm-snackbar__row {
		display: flex;
		align-items: center;
		gap: var(--ca-space-3);
		flex: 1;
		min-width: 0;
		color: var(--ca-text-secondary);
	}
	.lm-snackbar__text {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.lm-snackbar__title {
		color: var(--ca-text-primary);
		font-weight: 600;
		font-variant-numeric: tabular-nums;
	}
	.lm-snackbar__more {
		margin-left: var(--ca-space-1);
		color: var(--ca-text-secondary);
		font-weight: 400;
	}
	.lm-snackbar__subject {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: var(--ca-font-size-caption);
	}
	.lm-snackbar__close {
		display: grid;
		place-items: center;
		width: var(--lm-tool-sm);
		height: var(--lm-tool-sm);
		flex-shrink: 0;
		border: none;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-snackbar__close:hover {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-snackbar__close:focus-visible {
		outline: var(--lm-stroke) solid var(--ca-focus-ring);
		outline-offset: var(--lm-stroke);
	}
	.lm-snackbar__bar {
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		--ca-progress-height: var(--lm-accent);
	}
	@media (max-width: 640px) {
		.lm-snackbar {
			left: var(--ca-space-4);
			width: calc(100vw - var(--ca-space-8));
		}
	}
</style>
