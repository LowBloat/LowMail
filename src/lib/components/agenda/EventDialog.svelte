<script lang="ts">
	// dav: creates, changes and deletes a simple event. A repeating event
	// keeps its times (only its title, place and notes change); one in a
	// read-only calendar is only shown.
	import { Alert, Button, Dialog, Row, Select, Switch, TextArea, TextField, toast } from "@codeatlasdev/ui";
	import { Repeat, Trash2 } from "@lucide/svelte";
	import { untrack } from "svelte";
	import { fieldsOf, inputOf, newFields, type EventFields, type Occurrence } from "../../dav";
	import { dav } from "../../state/dav.svelte";
	import { confirm } from "../../state/dialogs.svelte";
	import { errorText, t } from "../../i18n/index.svelte";

	let { open = $bindable(false), occurrence, day }: { open?: boolean; occurrence: Occurrence | null; day: Date } = $props();

	let fields = $state<EventFields>(newFields(new Date()));
	let calendar = $state("");
	let error = $state("");
	let busy = $state(false);

	const existing = $derived(occurrence !== null);
	const readonly = $derived(!!occurrence && !!dav.calendar(occurrence.calendar)?.readonly);
	const recurring = $derived(!!occurrence?.recurring);
	const calendars = $derived(dav.writable.map((c) => ({ value: c.href, label: c.name })));

	// Fresh fields each time it opens.
	$effect(() => {
		if (!open) return;
		untrack(() => {
			fields = occurrence ? fieldsOf(occurrence) : newFields(day);
			const preferred = dav.status?.settings.defaultCalendar;
			calendar = dav.writable.find((c) => c.href === preferred)?.href ?? dav.writable[0]?.href ?? "";
			error = "";
		});
	});

	async function save(e?: SubmitEvent) {
		e?.preventDefault();
		if (readonly || busy) return;
		if (!fields.summary.trim()) {
			error = t("agenda.error.title");
			return;
		}
		const input = inputOf(fields);
		if (input === "invalid" || input === "order") {
			error = t(input === "order" ? "agenda.error.order" : "agenda.error.dates");
			return;
		}
		busy = true;
		try {
			await dav.save(input, occurrence?.href ?? null, occurrence ? null : calendar || null);
			open = false;
			toast.success(t("agenda.saved"));
		} catch (err) {
			error = errorText(err);
		} finally {
			busy = false;
		}
	}

	async function remove() {
		if (!occurrence || readonly || busy) return;
		const ok = await confirm({
			title: t("agenda.delete.title", { name: occurrence.summary || t("invite.untitled") }),
			description: recurring ? t("agenda.delete.series") : undefined,
			confirmLabel: t("action.delete"),
			destructive: true,
		});
		if (!ok) return;
		busy = true;
		try {
			await dav.remove(occurrence.href);
			open = false;
			toast.success(t("agenda.deleted"));
		} catch (err) {
			error = errorText(err);
		} finally {
			busy = false;
		}
	}
</script>

<Dialog bind:open title={existing ? t("agenda.edit") : t("agenda.new")} size="md">
	<form class="lm-event" onsubmit={save}>
		<TextField label={t("agenda.field.title")} bind:value={fields.summary} required disabled={readonly} oninput={() => (error = "")} />
		{#if recurring}
			<p class="lm-hint lm-event__note"><Repeat size={14} /> {t("agenda.recurringHint")}</p>
		{/if}
		{#if readonly}
			<Alert severity="info">{t("agenda.readonly")}</Alert>
		{/if}
		<Switch label={t("agenda.allDay")} bind:checked={fields.allDay} disabled={readonly || recurring} />
		<div class="lm-event__times">
			<label class="lm-event__label" for="lm-event-start">{t("agenda.field.start")}</label>
			<div class="lm-event__pair">
				<input id="lm-event-start" class="lm-input" type="date" bind:value={fields.startDate} disabled={readonly || recurring} oninput={() => (error = "")} />
				{#if !fields.allDay}
					<input class="lm-input" type="time" aria-label={t("agenda.field.startTime")} bind:value={fields.startTime} disabled={readonly || recurring} oninput={() => (error = "")} />
				{/if}
			</div>
			<label class="lm-event__label" for="lm-event-end">{t("agenda.field.end")}</label>
			<div class="lm-event__pair">
				<input id="lm-event-end" class="lm-input" type="date" bind:value={fields.endDate} disabled={readonly || recurring} oninput={() => (error = "")} />
				{#if !fields.allDay}
					<input class="lm-input" type="time" aria-label={t("agenda.field.endTime")} bind:value={fields.endTime} disabled={readonly || recurring} oninput={() => (error = "")} />
				{/if}
			</div>
		</div>
		<TextField label={t("agenda.field.location")} bind:value={fields.location} disabled={readonly} />
		<TextArea label={t("agenda.field.notes")} bind:value={fields.description} rows={3} maxlength={20000} disabled={readonly} />
		{#if !existing && calendars.length > 1}
			<Select label={t("agenda.field.calendar")} value={calendar} options={calendars} onchange={(v) => (calendar = v)} />
		{/if}
		{#if error}<p class="lm-event__error" role="alert">{error}</p>{/if}
	</form>
	{#snippet actions()}
		<Row gap={8} justify="flex-end">
			{#if existing && !readonly}
				<Button variant="ghost" tone="neutral" disabled={busy} onclick={remove}>
					{#snippet leading()}<Trash2 size={14} />{/snippet}
					{t("action.delete")}
				</Button>
				<span class="lm-spacer"></span>
			{/if}
			<Button variant="ghost" onclick={() => (open = false)}>{readonly ? t("agenda.close") : t("action.cancel")}</Button>
			{#if !readonly}
				<Button variant="filled" loading={busy} onclick={() => save()}>{t("action.save")}</Button>
			{/if}
		</Row>
	{/snippet}
</Dialog>

<style>
	.lm-event {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-3);
	}
	.lm-event__note {
		display: flex;
		align-items: center;
		gap: var(--ca-space-1-5);
		margin: 0;
	}
	.lm-event__times {
		display: grid;
		grid-template-columns: max-content 1fr;
		align-items: center;
		gap: var(--ca-space-2) var(--ca-space-3);
	}
	.lm-event__label {
		font-size: var(--ca-font-size-button);
		color: var(--ca-text-secondary);
	}
	.lm-event__pair {
		display: flex;
		gap: var(--ca-space-2);
		min-width: 0;
	}
	.lm-event__pair input {
		flex: 1;
	}
	.lm-event__error {
		margin: 0;
		color: var(--lm-danger);
		font-size: var(--ca-font-size-body2);
	}
</style>
