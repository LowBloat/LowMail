<script lang="ts">
	// labels-snooze-schedule: the "Scheduled" list, in place of a folder.
	import { Button, EmptyState } from "@codeatlasdev/ui";
	import { CalendarClock, Clock, Menu, Paperclip, PenLine, TriangleAlert } from "@lucide/svelte";
	import { scheduled } from "../../state/scheduled.svelte";
	import { errorText, t } from "../../i18n/index.svelte";
	import { formatAddress, whenText } from "../../format";
	import { SCHEDULE_PRESETS } from "../../timing";
	import WhenDialog from "./WhenDialog.svelte";
	import type { Address } from "../../types";

	let { narrow = false, onfolders }: { narrow?: boolean; onfolders?: () => void } = $props();

	let changing = $state(false);
	const current = $derived(scheduled.list.find((i) => i.id === scheduled.selected) ?? null);
	const to = (list: Address[]) => list.map((a) => formatAddress(a)).join(", ");
</script>

<div class="lm-sched">
	<div class="lm-bar">
		{#if narrow}
			<button type="button" class="lm-sched__tool" aria-label={t("folders.title")} onclick={() => onfolders?.()}><Menu size={16} /></button>
		{/if}
		<span class="lm-bar__title">{t("scheduled.title")}</span>
		<span class="lm-hint">{t("scheduled.count", { n: scheduled.count })}</span>
	</div>
	<p class="lm-hint lm-sched__rule" role="note">{scheduled.rule}</p>
	<div class="lm-sched__body">
		<ul class="lm-sched__list" aria-label={t("scheduled.title")}>
			{#each scheduled.list as item (item.id)}
				<li>
					<button type="button" class="lm-sched__row" class:lm-sched__row--open={scheduled.selected === item.id} aria-current={scheduled.selected === item.id ? "true" : undefined} onclick={() => (scheduled.selected = item.id)}>
						<span class="lm-sched__when">
							{#if item.status === "failed"}<TriangleAlert size={14} />{:else}<Clock size={14} />{/if}
							{whenText(item.sendAt)}
						</span>
						<span class="lm-sched__to lm-ellipsis">{to(item.recipients) || t("scheduled.noRecipients")}</span>
						<span class="lm-sched__subject lm-ellipsis">
							{item.subject || t("message.noSubject")}
							{#if item.files}<Paperclip size={12} />{/if}
						</span>
					</button>
				</li>
			{:else}
				<li class="lm-sched__empty">
					<EmptyState icon={CalendarClock} title={t("scheduled.empty")} description={t("scheduled.emptyHint")} bare />
				</li>
			{/each}
		</ul>
		{#if current}
			<section class="lm-sched__detail" aria-label={current.subject || t("message.noSubject")}>
				<h2 class="lm-sched__title">{current.subject || t("message.noSubject")}</h2>
				<dl class="lm-sched__facts">
					<dt>{t("scheduled.sendsAt")}</dt>
					<dd>{whenText(current.sendAt)}</dd>
					<dt>{t("message.to")}</dt>
					<dd>{to(current.recipients)}</dd>
					{#if current.files}
						<dt>{t("message.attachments")}</dt>
						<dd>{current.files}</dd>
					{/if}
				</dl>
				{#if current.status === "failed"}
					<p class="lm-sched__error" role="alert">{t("scheduled.failedHint")} {current.error ? errorText(current.error) : ""}</p>
				{:else if current.status === "sending"}
					<p class="lm-hint">{t("scheduled.sending")}</p>
				{/if}
				<div class="lm-sched__actions">
					<Button variant="filled" disabled={current.status === "sending"} onclick={() => (changing = true)}>
						{#snippet leading()}<Clock size={15} />{/snippet}
						{t("scheduled.change")}
					</Button>
					<Button variant="outlined" disabled={current.status === "sending"} onclick={() => scheduled.edit(current.id)}>
						{#snippet leading()}<PenLine size={15} />{/snippet}
						{t("scheduled.edit")}
					</Button>
				</div>
				<p class="lm-hint">{t("scheduled.editHint")}</p>
			</section>
		{/if}
	</div>
</div>

{#if current}
	<WhenDialog
		bind:open={changing}
		title={t("scheduled.changeTitle")}
		notice={scheduled.rule}
		ids={SCHEDULE_PRESETS}
		confirmLabel={t("scheduled.change")}
		onpick={(at) => current && void scheduled.reschedule(current.id, at)}
	/>
{/if}

<style>
	.lm-sched {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
	}
	.lm-sched__tool {
		width: var(--lm-tool);
		height: var(--lm-tool);
		display: grid;
		place-items: center;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-sched__rule {
		margin: 0;
		padding: var(--ca-space-2) var(--ca-space-4);
		border-bottom: 1px solid var(--ca-outline-subtle);
	}
	.lm-sched__body {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-wrap: wrap;
	}
	.lm-sched__list {
		flex: 1 1 var(--lm-list-w);
		min-width: 0;
		list-style: none;
		margin: 0;
		padding: 0;
		overflow: auto;
	}
	.lm-sched__row {
		width: 100%;
		display: grid;
		gap: var(--ca-space-1);
		padding: var(--ca-space-2-5) var(--ca-space-4);
		border: 0;
		border-bottom: 1px solid var(--ca-outline-subtle);
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.lm-sched__row:hover {
		background: var(--lm-row-hover);
	}
	.lm-sched__row--open {
		background: var(--lm-row-open);
	}
	.lm-sched__when {
		display: flex;
		align-items: center;
		gap: var(--ca-space-1-5);
		font-weight: 600;
	}
	.lm-sched__to {
		color: var(--ca-text-secondary);
	}
	.lm-sched__subject {
		display: flex;
		align-items: center;
		gap: var(--ca-space-1-5);
	}
	.lm-sched__empty {
		padding: var(--ca-space-6);
	}
	.lm-sched__detail {
		flex: 2 1 var(--lm-list-w);
		min-width: 0;
		padding: var(--ca-space-5);
		border-left: 1px solid var(--ca-outline-subtle);
		overflow: auto;
	}
	.lm-sched__title {
		margin: 0 0 var(--ca-space-4);
		font-size: var(--ca-font-size-h4);
	}
	.lm-sched__facts {
		display: grid;
		grid-template-columns: auto 1fr;
		gap: var(--ca-space-1-5) var(--ca-space-4);
		margin: 0 0 var(--ca-space-4);
	}
	.lm-sched__facts dt {
		color: var(--ca-text-secondary);
	}
	.lm-sched__facts dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.lm-sched__error {
		color: var(--ca-text-danger);
	}
	.lm-sched__actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--ca-space-2-5);
		margin-bottom: var(--ca-space-2-5);
	}
</style>
