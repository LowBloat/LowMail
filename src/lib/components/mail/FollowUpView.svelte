<script lang="ts">
	// unified-followup: the "Follow up" list, in place of a folder. Due
	// reminders first, then the ones waiting for their time.
	import { Button, EmptyState } from "@codeatlasdev/ui";
	import { AlarmClockCheck, Check, Clock, ExternalLink, MailQuestionMark, Menu } from "@lucide/svelte";
	import { followups } from "../../state/followups.svelte";
	import { t } from "../../i18n/index.svelte";
	import { formatAddress, whenText } from "../../format";
	import { FOLLOW_UP_PRESETS } from "../../followup";
	import WhenDialog from "./WhenDialog.svelte";
	import type { Address, FollowUpItem } from "../../types";

	let { narrow = false, onfolders }: { narrow?: boolean; onfolders?: () => void } = $props();

	let changing = $state(false);
	const current = $derived(followups.list.find((i) => i.id === followups.selected) ?? null);
	const due = $derived(followups.list.filter((i) => i.due));
	const waiting = $derived(followups.list.filter((i) => !i.due));
	const names = (list: Address[]) => list.map((a) => formatAddress(a)).join(", ");

	function what(item: FollowUpItem) {
		return item.kind === "noReply" ? t("followup.noReply") : t("followup.reminder");
	}

	function people(item: FollowUpItem) {
		const who = names(item.people);
		if (!who) return "";
		return item.kind === "noReply" ? t("followup.sentTo", { to: who }) : t("followup.from", { from: who });
	}
</script>

{#snippet row(item: FollowUpItem)}
	<li>
		<button
			type="button"
			class="lm-follow__row"
			class:lm-follow__row--open={followups.selected === item.id}
			class:lm-follow__row--due={item.due}
			aria-current={followups.selected === item.id ? "true" : undefined}
			onclick={() => (followups.selected = item.id)}
			ondblclick={() => followups.openMessage(item.id)}
			data-testid="followup-row"
		>
			<span class="lm-follow__when">
				{#if item.kind === "noReply"}<MailQuestionMark size={14} />{:else}<AlarmClockCheck size={14} />{/if}
				{whenText(item.dueAt)}
			</span>
			<span class="lm-follow__subject lm-ellipsis">{item.subject || t("message.noSubject")}</span>
			<span class="lm-follow__people lm-ellipsis">{people(item) || what(item)}</span>
		</button>
	</li>
{/snippet}

<div class="lm-follow">
	<div class="lm-bar">
		{#if narrow}
			<button type="button" class="lm-follow__tool" aria-label={t("folders.title")} onclick={() => onfolders?.()}><Menu size={16} /></button>
		{/if}
		<span class="lm-bar__title">{t("followup.title")}</span>
		<span class="lm-hint">{t("followup.count", { n: followups.due })}</span>
	</div>
	<p class="lm-hint lm-follow__rule" role="note">{followups.rule}</p>
	<div class="lm-follow__body">
		<div class="lm-follow__lists">
			{#if !followups.list.length}
				<div class="lm-follow__empty">
					<EmptyState icon={MailQuestionMark} title={t("followup.empty")} description={t("followup.emptyHint")} bare />
				</div>
			{/if}
			{#if due.length}
				<h2 class="lm-follow__heading" id="lm-follow-due">{t("followup.dueNow")}</h2>
				<ul class="lm-follow__list" aria-labelledby="lm-follow-due">
					{#each due as item (item.id)}{@render row(item)}{/each}
				</ul>
			{/if}
			{#if waiting.length}
				<h2 class="lm-follow__heading" id="lm-follow-waiting">{t("followup.waiting")}</h2>
				<ul class="lm-follow__list" aria-labelledby="lm-follow-waiting">
					{#each waiting as item (item.id)}{@render row(item)}{/each}
				</ul>
			{/if}
		</div>
		{#if current}
			<section class="lm-follow__detail" aria-label={current.subject || t("message.noSubject")}>
				<h2 class="lm-follow__title">{current.subject || t("message.noSubject")}</h2>
				<dl class="lm-follow__facts">
					<dt>{t("followup.kind")}</dt>
					<dd>{what(current)}</dd>
					{#if current.people.length}
						<dt>{current.kind === "noReply" ? t("message.to") : t("message.from")}</dt>
						<dd>{names(current.people)}</dd>
					{/if}
					{#if current.kind === "noReply"}
						<dt>{t("followup.sentAt")}</dt>
						<dd>{whenText(current.sentAt)}</dd>
					{/if}
					<dt>{current.due ? t("followup.dueSince") : t("followup.dueAt")}</dt>
					<dd>{whenText(current.dueAt)}</dd>
				</dl>
				{#if current.due && current.kind === "noReply"}
					<p class="lm-hint">{t("followup.noReplyHint")}</p>
				{/if}
				<div class="lm-follow__actions">
					<Button variant="filled" onclick={() => followups.openMessage(current.id)}>
						{#snippet leading()}<ExternalLink size={15} />{/snippet}
						{t("followup.open")}
					</Button>
					<Button variant="outlined" onclick={() => (changing = true)}>
						{#snippet leading()}<Clock size={15} />{/snippet}
						{t("followup.remindLater")}
					</Button>
					<Button variant="ghost" onclick={() => followups.done(current.id)}>
						{#snippet leading()}<Check size={15} />{/snippet}
						{current.due ? t("followup.done") : t("followup.cancel")}
					</Button>
				</div>
			</section>
		{/if}
	</div>
</div>

{#if current}
	<WhenDialog
		bind:open={changing}
		title={t("followup.remindLater")}
		notice={followups.rule}
		ids={FOLLOW_UP_PRESETS}
		confirmLabel={t("followup.set")}
		onpick={(at) => current && void followups.later(current.id, at)}
	/>
{/if}

<style>
	.lm-follow {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
	}
	.lm-follow__tool {
		width: var(--lm-tool);
		height: var(--lm-tool);
		display: grid;
		place-items: center;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-follow__rule {
		margin: 0;
		padding: var(--ca-space-2) var(--ca-space-4);
		border-bottom: 1px solid var(--ca-outline-subtle);
	}
	.lm-follow__body {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-wrap: wrap;
	}
	.lm-follow__lists {
		flex: 1 1 var(--lm-list-w);
		min-width: 0;
		overflow: auto;
	}
	.lm-follow__heading {
		margin: 0;
		padding: var(--ca-space-2-5) var(--ca-space-4) var(--ca-space-1);
		font-size: var(--ca-font-size-caption);
		font-weight: 600;
		text-transform: uppercase;
		color: var(--ca-text-secondary);
	}
	.lm-follow__list {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.lm-follow__row {
		width: 100%;
		display: grid;
		gap: var(--ca-space-1);
		padding: var(--ca-space-2-5) var(--ca-space-4);
		border: 0;
		border-bottom: 1px solid var(--ca-outline-subtle);
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.lm-follow__row:hover {
		background: var(--lm-row-hover);
	}
	.lm-follow__row--due {
		color: var(--ca-text-primary);
	}
	.lm-follow__row--open {
		background: var(--lm-row-open);
	}
	.lm-follow__when {
		display: flex;
		align-items: center;
		gap: var(--ca-space-1-5);
		font-weight: 600;
	}
	.lm-follow__subject {
		color: var(--ca-text-primary);
	}
	.lm-follow__empty {
		padding: var(--ca-space-6);
	}
	.lm-follow__detail {
		flex: 2 1 var(--lm-list-w);
		min-width: 0;
		padding: var(--ca-space-5);
		border-left: 1px solid var(--ca-outline-subtle);
		overflow: auto;
	}
	.lm-follow__title {
		margin: 0 0 var(--ca-space-4);
		font-size: var(--ca-font-size-h4);
	}
	.lm-follow__facts {
		display: grid;
		grid-template-columns: auto 1fr;
		gap: var(--ca-space-1-5) var(--ca-space-4);
		margin: 0 0 var(--ca-space-4);
	}
	.lm-follow__facts dt {
		color: var(--ca-text-secondary);
	}
	.lm-follow__facts dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.lm-follow__actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--ca-space-2-5);
		margin-bottom: var(--ca-space-2-5);
	}
</style>
