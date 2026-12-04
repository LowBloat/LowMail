<script lang="ts">
	// labels-snooze-schedule: puts labels on the selected messages or takes
	// them off (`L`, menus, palette). Typing a new name offers to create it.
	import { Dialog, toast } from "@codeatlasdev/ui";
	import { focusTextField } from "@codeatlasdev/ui/actions";
	import { Check, Minus, Plus } from "@lucide/svelte";
	import { labels } from "../../state/labels.svelte";
	import { mail, type RowKey } from "../../state/mail.svelte";
	import { t } from "../../i18n/index.svelte";

	let query = $state("");
	let active = $state(0);
	let input: HTMLInputElement | undefined = $state();
	/** The messages the picker acts on, fixed when it opens. */
	let keys = $state<RowKey[]>([]);
	/** unified-followup: their account when it is not the open one; its labels are offered. */
	let account = $state<string | null>(null);

	$effect(() => {
		const onOpen = () => {
			const targets = mail.targets;
			const of = mail.accountOf(targets);
			if (of === undefined) {
				toast.info(t("unified.oneAccount"));
				return;
			}
			keys = targets;
			account = of;
			if (keys.length) labels.picking = true;
		};
		window.addEventListener("lm:labels", onOpen);
		return () => window.removeEventListener("lm:labels", onOpen);
	});

	$effect(() => {
		if (labels.picking) {
			query = "";
			active = 0;
			requestAnimationFrame(() => input && focusTextField(input));
		}
	});

	const all = $derived(labels.listFor(account ?? undefined));
	const options = $derived(all.filter((l) => l.name.toLowerCase().includes(query.trim().toLowerCase())));
	// New labels are made in the open account.
	const canOffer = $derived(!account && !!query.trim() && labels.canCreate && !all.some((l) => l.name.toLowerCase() === query.trim().toLowerCase()));
	const count = $derived(options.length + (canOffer ? 1 : 0));

	function choose(i: number) {
		if (i < options.length) void labels.toggle(options[i], keys);
		else if (canOffer) {
			labels.picking = false;
			labels.applyTo = keys;
			labels.startCreate(query.trim());
		}
	}

	function onKey(e: KeyboardEvent) {
		if (e.key === "ArrowDown") (e.preventDefault(), (active = Math.min(count - 1, active + 1)));
		if (e.key === "ArrowUp") (e.preventDefault(), (active = Math.max(0, active - 1)));
		if (e.key === "Enter" && count) (e.preventDefault(), choose(active));
	}
</script>

<Dialog bind:open={labels.picking} title={t("labels.pickTitle", { n: keys.length })} size="sm">
	<input bind:this={input} class="lm-input lm-pick__filter" placeholder={t("labels.filter")} aria-label={t("labels.filter")} bind:value={query} onkeydown={onKey} oninput={() => (active = 0)} />
	<ul class="lm-pick" role="listbox" aria-label={t("labels.title")} aria-multiselectable="true">
		{#each options as l, i (l.id)}
			{@const mark = labels.mark(l, keys)}
			<li role="option" aria-selected={mark === "all"}>
				<button type="button" class="lm-pick__item" class:lm-pick__item--active={i === active} onclick={() => choose(i)} onmouseenter={() => (active = i)}>
					<span class="lm-pick__box" aria-hidden="true">
						{#if mark === "all"}<Check size={13} />{:else if mark === "some"}<Minus size={13} />{/if}
					</span>
					<span class="lm-label-dot" data-color={l.color}></span>
					<span class="lm-ellipsis">{l.name}</span>
				</button>
			</li>
		{/each}
		{#if canOffer}
			<li role="option" aria-selected="false">
				<button type="button" class="lm-pick__item" class:lm-pick__item--active={active === options.length} onclick={() => choose(options.length)} onmouseenter={() => (active = options.length)}>
					<span class="lm-pick__box" aria-hidden="true"><Plus size={13} /></span>
					<span class="lm-ellipsis">{t("labels.createNamed", { name: query.trim() })}</span>
				</button>
			</li>
		{/if}
		{#if !count}
			<li class="lm-hint lm-pick__none">{account ? t("labels.noneYet") : labels.canCreate ? t("labels.noneYet") : t("labels.cannotCreate")}</li>
		{/if}
	</ul>
</Dialog>

<style>
	.lm-pick__filter {
		width: 100%;
		box-sizing: border-box;
		margin-bottom: var(--ca-space-2-5);
	}
	.lm-pick {
		list-style: none;
		margin: 0;
		padding: 0;
		max-height: 50vh;
		overflow: auto;
		border: 1px solid var(--ca-outline-subtle);
	}
	.lm-pick__item {
		width: 100%;
		display: flex;
		align-items: center;
		gap: var(--ca-space-2-5);
		height: var(--lm-menu-row);
		padding: 0 var(--ca-space-3);
		border: 0;
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.lm-pick__item--active {
		background: var(--lm-row-open);
	}
	.lm-pick__box {
		width: var(--lm-icon);
		height: var(--lm-icon);
		flex-shrink: 0;
		display: grid;
		place-items: center;
		border: 1px solid var(--ca-outline-strong);
	}
	.lm-pick__none {
		padding: var(--ca-space-4);
	}
</style>
