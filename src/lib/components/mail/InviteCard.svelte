<script lang="ts">
	import { Badge, Button, TextArea, toast } from "@codeatlasdev/ui";
	import { CalendarCheck, CalendarDays, CalendarPlus, CalendarX, Check, CircleQuestionMark, Clock, Download, MapPin, MessageSquareText, Repeat, User, Users, X } from "@lucide/svelte";
	import { callAs, currentAccountId } from "../../api";
	import { saveAttachment } from "../../message-files";
	import { app } from "../../state/app.svelte";
	import { dav } from "../../state/dav.svelte";
	import type { CalendarOutcome } from "../../dav";
	import { errorText, i18n, t } from "../../i18n/index.svelte";
	import { displayName } from "../../format";
	import { describeRecurrence, describeWhen } from "../../invite-time";
	import type { Attendee, Invite, Message, MyResponse, PartStat } from "../../types";
	import LinkedText from "../LinkedText.svelte";

	let { message, invite }: { message: Message; invite: Invite } = $props();

	/** Attendees listed before "show all". */
	const FEW = 6;

	let answer = $state<MyResponse | null>(null);
	let sending = $state<PartStat | null>(null);
	let noteOpen = $state(false);
	let note = $state("");
	let allAttendees = $state(false);
	/** dav: what this card just did to the calendar (`null`: as the message says). */
	let filed = $state<boolean | null>(null);
	let filing = $state(false);

	const response = $derived(answer ?? invite.response);
	const cancelled = $derived(invite.method === "cancel" || invite.status === "cancelled");
	const when = $derived(invite.start ? describeWhen(invite.start, invite.end, i18n.dateLocale) : null);
	const repeats = $derived(invite.recurrence ? describeRecurrence(invite.recurrence, t, i18n.dateLocale) : null);
	const occurrence = $derived(invite.recurrenceId ? describeWhen(invite.recurrenceId, null, i18n.dateLocale).text : null);
	const shown = $derived(allAttendees ? invite.attendees : invite.attendees.slice(0, FEW));
	const hidden = $derived(invite.attendees.length - shown.length + invite.moreAttendees);
	const replier = $derived(invite.method === "reply" ? (invite.attendees[0] ?? null) : null);
	const inCalendar = $derived(filed ?? invite.inCalendar);
	const account = $derived(message.account ?? currentAccountId());

	/** dav: says what became of the event in the calendar. */
	function outcomeText(o: CalendarOutcome | undefined): string | undefined {
		if (!o) return undefined;
		if (o.type === "saved") {
			filed = true;
			return t("dav.invite.saved", { calendar: o.calendar });
		}
		if (o.type === "removed") {
			filed = false;
			return t("dav.invite.removed");
		}
		if (o.type === "failed") toast.error(t("dav.invite.failed"), { description: o.message });
		return undefined;
	}

	/** dav: adds an event sent to add, or takes a cancelled one out. */
	async function file(method: "calendar.addEvent" | "calendar.removeEvent") {
		if (filing) return;
		filing = true;
		try {
			const o = await callAs<CalendarOutcome>(account, method, { folder: message.folder, uid: message.uid, part: invite.part, eventUid: invite.uid });
			const text = outcomeText(o);
			if (o.type === "unchanged") filed = false;
			if (text) toast.success(text);
		} catch (e) {
			toast.error(errorText(e));
		} finally {
			filing = false;
		}
	}

	function kind(): string {
		switch (invite.method) {
			case "request":
				return invite.sequence > 0 ? t("invite.kind.update") : t("invite.kind.request");
			case "cancel":
				return t("invite.kind.cancel");
			case "reply":
				return t("invite.kind.reply");
			default:
				return t("invite.kind.event");
		}
	}

	function who(a: { name?: string | null; email: string }): string {
		return app.isMine(a.email) ? t("message.me") : displayName(a);
	}

	function statusTone(s: PartStat): "success" | "danger" | "warning" | "neutral" {
		return s === "accepted" ? "success" : s === "declined" ? "danger" : s === "tentative" ? "warning" : "neutral";
	}

	function attendeeLabel(a: Attendee): string {
		const name = a.me ? t("invite.you") : displayName(a);
		return a.role === "optional" ? t("invite.optional", { name }) : name;
	}

	async function respond(status: PartStat) {
		if (sending) return;
		sending = status;
		try {
			// The message's own account (the lists of every account).
			const answered = await callAs<MyResponse & { calendar?: CalendarOutcome }>(account, "calendar.respond", {
				folder: message.folder,
				uid: message.uid,
				part: invite.part,
				eventUid: invite.uid,
				status,
				comment: note.trim() || null,
				subject: t(`invite.subject.${status}`, { summary: invite.summary || t("invite.untitled") }),
				saveCopy: app.settings.saveSent,
			});
			answer = { status: answered.status, at: answered.at, current: answered.current };
			noteOpen = false;
			note = "";
			toast.success(t("invite.sent", { who: invite.organizer ? displayName(invite.organizer) : "" }), { description: outcomeText(answered.calendar) });
		} catch (e) {
			toast.error(errorText(e));
		} finally {
			sending = null;
		}
	}
</script>

<section class="lm-invite" class:lm-invite--cancelled={cancelled} aria-label={t("invite.label")} data-testid="invite-card">
	<div class="lm-invite__kind">
		<CalendarDays size={15} aria-hidden="true" />
		<span>{kind()}</span>
		{#if cancelled}<Badge tone="danger" subtle size="sm">{t("invite.cancelled")}</Badge>{/if}
		{#if inCalendar && !cancelled}
			<span class="lm-invite__filed" data-testid="invite-in-calendar"><CalendarCheck size={13} aria-hidden="true" />{t("dav.invite.inCalendar")}</span>
		{/if}
	</div>
	<h2 class="lm-invite__title" class:lm-invite__title--struck={cancelled}>{invite.summary || t("invite.untitled")}</h2>

	{#if replier}
		<p class="lm-invite__replied">
			<Badge tone={statusTone(replier.status)} subtle size="sm">{t(`invite.status.${replier.status}`)}</Badge>
			<span>{t(`invite.replied.${replier.status}`, { who: who(replier) })}</span>
		</p>
	{/if}

	<dl class="lm-invite__facts">
		{#if occurrence}
			<dt><CalendarDays size={14} aria-label={t("invite.occurrence")} /></dt>
			<dd>{t("invite.onlyOccurrence", { date: occurrence })}</dd>
		{/if}
		{#if when}
			<dt><Clock size={14} aria-label={t("invite.when")} /></dt>
			<dd>
				<span>{when.text}</span>
				{#if when.original}<span class="lm-hint lm-invite__zone">{t("invite.theirTime", { time: when.original })}</span>{/if}
			</dd>
		{/if}
		{#if repeats}
			<dt><Repeat size={14} aria-label={t("invite.repeats")} /></dt>
			<dd>{repeats}</dd>
		{/if}
		{#if invite.location}
			<dt><MapPin size={14} aria-label={t("invite.where")} /></dt>
			<dd class="lm-invite__text"><LinkedText text={invite.location} /></dd>
		{/if}
		{#if invite.organizer}
			<dt><User size={14} aria-label={t("invite.organizer")} /></dt>
			<dd>{t("invite.organizedBy", { who: who(invite.organizer) })} <span class="lm-hint">&lt;{invite.organizer.email}&gt;</span></dd>
		{/if}
		{#if invite.attendees.length && !replier}
			<dt><Users size={14} aria-label={t("invite.attendees")} /></dt>
			<dd>
				<ul class="lm-invite__people">
					{#each shown as a (a.email)}
						<li title={a.email}>
							<span class="lm-ellipsis">{attendeeLabel(a)}</span>
							<Badge tone={statusTone(a.status)} subtle size="sm">{t(`invite.status.${a.status}`)}</Badge>
						</li>
					{/each}
				</ul>
				{#if hidden > 0 && !allAttendees && invite.attendees.length > FEW}
					<button type="button" class="lm-invite__more" onclick={() => (allAttendees = true)}>{t("invite.moreAttendees", { n: hidden })}</button>
				{:else if invite.moreAttendees}
					<span class="lm-hint">{t("invite.moreAttendees", { n: invite.moreAttendees })}</span>
				{/if}
			</dd>
		{/if}
	</dl>

	{#if response && invite.method === "request"}
		<p class="lm-invite__answer" data-testid="invite-answer">
			{t("invite.yourAnswer")}
			<Badge tone={statusTone(response.status)} subtle size="sm">{t(`invite.status.${response.status}`)}</Badge>
			{#if !response.current}<span class="lm-hint">{t("invite.changed")}</span>{/if}
		</p>
	{/if}

	{#if invite.canRespond && noteOpen}
		<TextArea label={t("invite.note")} bind:value={note} rows={2} maxlength={4000} placeholder={t("invite.notePlaceholder")} />
	{/if}
	<div class="lm-invite__actions">
		{#if invite.canRespond}
			<span class="lm-invite__ask">{t("invite.going")}</span>
			<Button size="sm" variant={response?.status === "accepted" ? "filled" : "outlined"} loading={sending === "accepted"} disabled={!!sending} onclick={() => respond("accepted")}>
				{#snippet leading()}<Check size={14} />{/snippet}
				{t("invite.accept")}
			</Button>
			<Button size="sm" variant={response?.status === "tentative" ? "filled" : "outlined"} tone="neutral" loading={sending === "tentative"} disabled={!!sending} onclick={() => respond("tentative")}>
				{#snippet leading()}<CircleQuestionMark size={14} />{/snippet}
				{t("invite.maybe")}
			</Button>
			<Button size="sm" variant={response?.status === "declined" ? "filled" : "outlined"} tone="neutral" loading={sending === "declined"} disabled={!!sending} onclick={() => respond("declined")}>
				{#snippet leading()}<X size={14} />{/snippet}
				{t("invite.decline")}
			</Button>
			{#if !noteOpen}
				<Button size="sm" variant="ghost" tone="neutral" onclick={() => (noteOpen = true)}>
					{#snippet leading()}<MessageSquareText size={14} />{/snippet}
					{t("invite.addNote")}
				</Button>
			{/if}
		{/if}
		{#if dav.enabled && invite.method === "publish" && !inCalendar}
			<Button size="sm" variant="outlined" loading={filing} onclick={() => file("calendar.addEvent")}>
				{#snippet leading()}<CalendarPlus size={14} />{/snippet}
				{t("dav.invite.add")}
			</Button>
		{/if}
		{#if dav.enabled && invite.method === "cancel" && inCalendar}
			<Button size="sm" variant="outlined" tone="neutral" loading={filing} onclick={() => file("calendar.removeEvent")}>
				{#snippet leading()}<CalendarX size={14} />{/snippet}
				{t("dav.invite.remove")}
			</Button>
		{/if}
		<span class="lm-spacer"></span>
		<Button size="sm" variant="ghost" tone="neutral" onclick={() => saveAttachment(message.folder, message.uid, invite.part, message.account)}>
			{#snippet leading()}<Download size={14} />{/snippet}
			{t("invite.download")}
		</Button>
	</div>
</section>

<style>
	.lm-invite {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-2-5);
		margin: 0 var(--ca-space-7) var(--ca-space-4);
		padding: var(--ca-space-3-5) var(--ca-space-4);
		border: 1px solid var(--lm-edge-frame);
		border-left: var(--lm-accent) solid var(--lm-signal);
		background: var(--ca-surface-sunken);
		font-size: var(--ca-font-size-button);
	}
	.lm-invite--cancelled {
		border-left-color: var(--lm-danger);
	}
	.lm-invite__kind {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2);
		color: var(--ca-text-secondary);
		font-size: var(--ca-font-size-caption);
		font-weight: 600;
		text-transform: uppercase;
		letter-spacing: 0.04em;
	}
	.lm-invite__filed {
		display: inline-flex;
		align-items: center;
		gap: var(--ca-space-1);
		margin-left: auto;
		color: var(--ca-brand-text);
		text-transform: none;
		letter-spacing: 0;
	}
	.lm-invite__title {
		margin: 0;
		font-size: var(--ca-font-size-h4);
		font-weight: 700;
		overflow-wrap: anywhere;
	}
	.lm-invite__title--struck {
		text-decoration: line-through;
		color: var(--ca-text-secondary);
	}
	.lm-invite__replied,
	.lm-invite__answer {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--ca-space-2);
		margin: 0;
	}
	.lm-invite__facts {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: var(--ca-space-1-5) var(--ca-space-3);
		margin: 0;
	}
	.lm-invite__facts dt {
		display: flex;
		padding-top: var(--ca-space-0-5);
		color: var(--ca-text-secondary);
	}
	.lm-invite__facts dd {
		margin: 0;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.lm-invite__zone {
		display: block;
	}
	.lm-invite__text {
		white-space: pre-line;
	}
	.lm-invite__people {
		list-style: none;
		margin: 0;
		padding: 0;
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-1);
	}
	.lm-invite__people li {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2);
		min-width: 0;
	}
	.lm-invite__more {
		margin-top: var(--ca-space-1);
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		text-decoration: underline;
		cursor: pointer;
	}
	.lm-invite__actions {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--ca-space-2);
	}
	.lm-invite__ask {
		font-weight: 600;
		margin-right: var(--ca-space-1);
	}
	@container (max-width: 400px) {
		.lm-invite {
			margin-left: var(--ca-space-4-5);
			margin-right: var(--ca-space-4-5);
		}
	}
</style>
