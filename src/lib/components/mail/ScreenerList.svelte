<script lang="ts">
	import { Avatar, Button, EmptyState, IconButton, Skeleton, Tooltip } from "@codeatlasdev/ui";
	import { Ban, CircleAlert, Menu, RefreshCw, UserCheck, UserRoundSearch } from "@lucide/svelte";
	import { keyOf, mail } from "../../state/mail.svelte";
	import { screener } from "../../state/screener.svelte";
	import { t } from "../../i18n/index.svelte";
	import { displayName, initials, listDate } from "../../format";

	let { narrow = false, onfolders }: { narrow?: boolean; onfolders?: () => void } = $props();

	$effect(() => {
		if (screener.showing) void screener.loadGroups();
	});

	const people = $derived(screener.groups.length);
</script>

<div class="lm-pane lm-screener" data-testid="screener">
	<div class="lm-bar">
		{#if narrow}
			<IconButton variant="ghost" size="sm" aria-label={t("folders.title")} onclick={onfolders}><Menu size={17} /></IconButton>
		{/if}
		<span class="lm-bar__title">{t("screener.folder")}</span>
		{#if people}<span class="lm-hint">{t("screener.people", { n: people })}</span>{/if}
		<span class="lm-spacer"></span>
		<Tooltip content={t("action.refresh")}>
			{#snippet triggerChild(props)}
				<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.refresh")} onclick={() => screener.loadGroups()}>
					<RefreshCw size={15} class={screener.loading ? "lm-spin" : ""} />
				</IconButton>
			{/snippet}
		</Tooltip>
	</div>
	<div class="lm-scroll lm-screener__scroll">
		<p class="lm-screener__intro">
			<UserRoundSearch size={16} aria-hidden="true" />
			<span>{screener.enabled ? t("screener.intro") : t("screener.introOff")}</span>
		</p>
		{#if screener.loading && !screener.groups.length}
			<div class="lm-screener__loading" aria-busy="true">
				<Skeleton variant="text" rows={3} />
				<Skeleton variant="text" rows={3} />
			</div>
		{:else if screener.error}
			<EmptyState icon={CircleAlert} title={t("screener.loadFailed")} description={screener.error}>
				{#snippet actions()}<Button variant="outlined" size="sm" onclick={() => screener.loadGroups()}>{t("action.retry")}</Button>{/snippet}
			</EmptyState>
		{:else if !screener.groups.length}
			<EmptyState icon={UserCheck} title={t("screener.empty")} description={t("screener.emptyHint")} />
		{:else}
			<ul class="lm-screener__groups" aria-label={t("screener.folder")}>
				{#each screener.groups as g (g.sender.email)}
					<li class="lm-screener__group" data-sender={g.sender.email}>
						<div class="lm-screener__who">
							<Avatar size="sm" fallback={initials(g.sender)} alt="" decorative />
							<div class="lm-screener__name">
								<strong class="lm-ellipsis">{displayName(g.sender)}</strong>
								<span class="lm-hint lm-ellipsis">{g.sender.email}</span>
							</div>
							<span class="lm-hint lm-screener__meta">{t("screener.messages", { n: g.count })} · {listDate(g.latest)}</span>
						</div>
						<ul class="lm-screener__messages">
							{#each g.messages as m (keyOf(m.folder, m.uid))}
								<li>
									<button
										type="button"
										class="lm-screener__message"
										class:lm-screener__message--unread={!m.flags.seen}
										class:lm-screener__message--open={mail.open === keyOf(m.folder, m.uid)}
										onclick={() => mail.openMessage(keyOf(m.folder, m.uid))}
									>
										<span class="lm-ellipsis">{m.subject || t("message.noSubject")}</span>
										<span class="lm-hint">{listDate(m.date)}</span>
									</button>
								</li>
							{/each}
							{#if g.count > g.messages.length}
								<li class="lm-hint lm-screener__more">{t("screener.more", { n: g.count - g.messages.length })}</li>
							{/if}
						</ul>
						<div class="lm-screener__actions">
							<Button size="sm" loading={screener.busy === g.sender.email} disabled={!!screener.busy} onclick={() => screener.decide(g, "allow")}>
								{#snippet leading()}<UserCheck size={14} />{/snippet}
								{t("screener.allow")}
							</Button>
							<Button size="sm" variant="outlined" tone="neutral" disabled={!!screener.busy} onclick={() => screener.decide(g, "block")}>
								{#snippet leading()}<Ban size={14} />{/snippet}
								{t("screener.block")}
							</Button>
						</div>
					</li>
				{/each}
			</ul>
		{/if}
	</div>
</div>

<style>
	.lm-screener {
		flex: 1;
		min-height: 0;
	}
	.lm-screener__scroll {
		display: flex;
		flex-direction: column;
	}
	.lm-screener__intro {
		display: flex;
		align-items: flex-start;
		gap: var(--ca-space-2-5);
		margin: var(--ca-space-3-5) var(--ca-space-4);
		padding: var(--ca-space-2-5) var(--ca-space-3-5);
		border-left: var(--lm-accent) solid var(--lm-signal);
		background: var(--ca-surface-sunken);
		color: var(--ca-text-secondary);
		font-size: var(--ca-font-size-button);
	}
	.lm-screener__loading {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-5);
		padding: var(--ca-space-4);
	}
	.lm-screener__groups {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.lm-screener__group {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-2);
		padding: var(--ca-space-3-5) var(--ca-space-4);
		border-top: 1px solid var(--ca-edge-separator);
	}
	.lm-screener__who {
		display: flex;
		align-items: center;
		gap: var(--ca-space-3);
		min-width: 0;
	}
	.lm-screener__name {
		flex: 1;
		min-width: 0;
		display: flex;
		flex-direction: column;
	}
	.lm-screener__meta {
		flex-shrink: 0;
		font-size: var(--ca-font-size-caption);
	}
	.lm-screener__messages {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.lm-screener__message {
		width: 100%;
		display: flex;
		justify-content: space-between;
		gap: var(--ca-space-3);
		padding: var(--ca-space-1-5) var(--ca-space-2);
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		font-size: var(--ca-font-size-button);
		text-align: left;
		cursor: pointer;
	}
	.lm-screener__message:hover {
		background: var(--lm-row-hover);
	}
	.lm-screener__message--unread {
		color: var(--ca-text-primary);
		font-weight: 650;
	}
	.lm-screener__message--open {
		background: var(--lm-row-open);
		color: var(--ca-text-primary);
	}
	.lm-screener__more {
		padding: var(--ca-space-1) var(--ca-space-2);
		font-size: var(--ca-font-size-caption);
	}
	.lm-screener__actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--ca-space-2);
	}
</style>
