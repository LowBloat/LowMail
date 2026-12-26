<script lang="ts">
	// dav: creates, changes and deletes a simple event. A repeating event
	// keeps its times (only its title, place and notes change); one in a
	// read-only calendar is only shown.
	import { Alert, Button, DatePicker, Dialog, Flex, Select, Switch, TextArea, TextField, Time, TimeField, parseTime, toast } from "@codeatlasdev/ui";
	import { Repeat, Trash2 } from "@lucide/svelte";
	import { untrack } from "svelte";
	import { fieldsOf, inputOf, newFields, type EventFields, type Occurrence } from "../../dav";
	import { dav } from "../../state/dav.svelte";
	import { confirm } from "../../state/dialogs.svelte";
	import { errorText, t } from "../../i18n/index.svelte";
	import { submitOnEnter } from "../../shortcuts";
	import LinkedText from "../LinkedText.svelte";

	let { open = $bindable(false), occurrence, day }: { open?: boolean; occurrence: Occurrence | null; day: Date } = $props();

	let fields = $state<EventFields>(newFields(new Date()));
	let calendar = $state("");
	let error = $state("");
	let busy = $state(false);

	const existing = $derived(occurrence !== null);
	const readonly = $derived(!!occurrence && !!dav.calendar(occurrence.calendar)?.readonly);
	const recurring = $derived(!!occurrence?.recurring);
	/** The times of a repeating event stay as they are. */
	const fixed = $derived(readonly || recurring);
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

	/** The fields keep `HH:MM` text; empty while a time is half typed. */
	const timeOf = (text: string) => (text ? parseTime(text) : undefined);
	const textOf = (time: Time | undefined) => time?.toString().slice(0, 5) ?? "";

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

<Dialog
	bind:open
	title={existing ? t("agenda.edit") : t("agenda.new")}
	size="md"
	data-ca-audit-ignore="button-hierarchy-order, target-size: Save is the last of the footer, Close the cross of the kit's header; the time segments are the kit's"
>
	<form class="lm-event" onsubmit={save} {@attach submitOnEnter}>
		<TextField label={t("agenda.field.title")} bind:value={fields.summary} required disabled={readonly} oninput={() => (error = "")} />
		{#if recurring}
			<p class="lm-hint lm-event__note"><Repeat size={14} /> {t("agenda.recurringHint")}</p>
		{/if}
		{#if readonly}
			<Alert severity="info">{t("agenda.readonly")}</Alert>
		{/if}
		<Switch label={t("agenda.allDay")} bind:checked={fields.allDay} disabled={fixed} />
		<div class="lm-event__times">
			<div class="lm-event__pair">
				<DatePicker label={t("agenda.field.start")} weekStartsOn="locale" bind:value={fields.startDate} disabled={fixed} onchange={() => (error = "")} />
				{#if !fields.allDay}
					<TimeField label={t("agenda.field.startTime")} value={timeOf(fields.startTime)} disabled={fixed} onchange={(v) => ((fields.startTime = textOf(v)), (error = ""))} />
				{/if}
			</div>
			<div class="lm-event__pair">
				<DatePicker label={t("agenda.field.end")} weekStartsOn="locale" bind:value={fields.endDate} disabled={fixed} onchange={() => (error = "")} />
				{#if !fields.allDay}
					<TimeField label={t("agenda.field.endTime")} value={timeOf(fields.endTime)} disabled={fixed} onchange={(v) => ((fields.endTime = textOf(v)), (error = ""))} />
				{/if}
			</div>
		</div>
		<TextField label={t("agenda.field.location")} bind:value={fields.location} disabled={readonly} />
		<TextArea label={t("agenda.field.notes")} bind:value={fields.description} rows={3} maxlength={20000} disabled={readonly} />
		<LinkedText only text={`${fields.location}\n${fields.description}`} />
		{#if !existing && calendars.length > 1}
			<Select label={t("agenda.field.calendar")} value={calendar} options={calendars} onchange={(v) => (calendar = v)} />
		{/if}
		<!-- On a phone the end of the form is under the fold, and Save seemed to do nothing. -->
		{#if error}<p class="lm-event__error" role="alert" {@attach (el) => el.scrollIntoView({ block: "nearest" })}>{error}</p>{/if}
	</form>
	{#snippet actions()}
		<Flex gap="2" justify="end">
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
		</Flex>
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
		gap: var(--ca-space-3);
	}
	.lm-event__pair {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(var(--lm-event-field-min-w), 1fr));
		gap: var(--ca-space-3);
	}
	.lm-event__error {
		margin: 0;
		color: var(--lm-danger);
		font-size: var(--ca-font-size-body2);
	}
</style>
