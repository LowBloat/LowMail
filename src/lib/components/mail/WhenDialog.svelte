<script lang="ts">
	// labels-snooze-schedule: picks a date and time from presets ("tomorrow
	// morning") or a custom one. Used to snooze, schedule and reschedule.
	import { Button, DatePicker, Dialog, Flex } from "@codeatlasdev/ui";
	import { untrack } from "svelte";
	import { t } from "../../i18n/index.svelte";
	import { whenText } from "../../format";
	import { submitOnEnter } from "../../shortcuts";
	import { defaultCustom, fromLocalInput, presets, toLocalInput, type PresetId } from "../../timing";

	let {
		open = $bindable(false),
		title,
		description = "",
		notice = "",
		ids,
		confirmLabel,
		onpick,
	}: {
		open?: boolean;
		title: string;
		description?: string;
		/** Shown under the choices (the web's sending rule). */
		notice?: string;
		ids: PresetId[];
		confirmLabel: string;
		onpick: (at: number) => void;
	} = $props();

	let custom = $state("");
	let error = $state("");
	let now = $state(new Date());

	// Fresh choices each time it opens; nothing else resets what was typed.
	$effect(() => {
		if (!open) return;
		untrack(() => {
			const n = new Date();
			now = n;
			custom = toLocalInput(defaultCustom(n));
			error = "";
		});
	});

	const choices = $derived(presets(ids, now));

	function pick(at: number) {
		open = false;
		onpick(at);
	}

	function submit(e?: SubmitEvent) {
		e?.preventDefault();
		const at = fromLocalInput(custom);
		if (at === null) error = t("when.invalid");
		else if (at <= Date.now() + 60_000) error = t("when.past");
		else pick(at);
	}
</script>

<Dialog bind:open {title} {description} size="sm">
	<ul class="lm-when" aria-label={title}>
		{#each choices as c (c.id)}
			<li>
				<button type="button" class="lm-when__item" data-preset={c.id} onclick={() => pick(c.at)}>
					<span class="lm-ellipsis">{t(`when.${c.id}`)}</span>
					<span class="lm-hint">{whenText(c.at)}</span>
				</button>
			</li>
		{/each}
	</ul>
	<form class="lm-when__custom" onsubmit={submit} {@attach submitOnEnter}>
		<DatePicker label={t("when.custom")} granularity="minute" weekStartsOn="locale" bind:value={custom} minValue={toLocalInput(now.getTime())} {error} onchange={() => (error = "")} />
	</form>
	{#if notice}<p class="lm-hint lm-when__notice">{notice}</p>{/if}
	{#snippet actions()}
		<Flex gap="2" justify="end">
			<Button variant="ghost" onclick={() => (open = false)}>{t("action.cancel")}</Button>
			<Button variant="filled" onclick={() => submit()}>{confirmLabel}</Button>
		</Flex>
	{/snippet}
</Dialog>

<style>
	.lm-when {
		list-style: none;
		margin: 0;
		padding: 0;
		border: 1px solid var(--ca-edge-surface);
	}
	.lm-when__item {
		width: 100%;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--ca-space-3);
		height: var(--lm-menu-row);
		padding: 0 var(--ca-space-3);
		border: 0;
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.lm-when__item:hover,
	.lm-when__item:focus-visible {
		background: var(--lm-row-open);
	}
	.lm-when__custom {
		margin-top: var(--ca-space-4);
	}
	.lm-when__notice {
		margin: var(--ca-space-3) 0 0;
	}
</style>
