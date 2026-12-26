<script lang="ts">
	// dav: the Agenda: the events of the calendars shown, as a month grid or
	// a list of the coming days, and the editor of simple events.
	import { Alert, Button, EmptyState, IconButton, SegmentedControl, Spinner, Tooltip, formatDate, toast } from "@codeatlasdev/ui";
	import { CalendarDays, ChevronLeft, ChevronRight, Plus, RefreshCw, Repeat } from "@lucide/svelte";
	import { addDays, addMonths, byDay, dayKey, monthGrid, span, startOfDay, type Occurrence } from "../../dav";
	import { dav } from "../../state/dav.svelte";
	import { errorText, i18n, t } from "../../i18n/index.svelte";
	import { openSettings } from "../../navigation";
	import EventDialog from "./EventDialog.svelte";

	type Mode = "month" | "list";
	/** Days the list shows. */
	const LIST_DAYS = 30;
	/** Events a month cell lists before "+N". */
	const PER_CELL = 3;

	let mode = $state<Mode>("month");
	/** A day of the month shown, or the list's first day. */
	let cursor = $state(startOfDay(new Date()));
	let events = $state<Occurrence[]>([]);
	let loading = $state(false);
	let dialogOpen = $state(false);
	let editing = $state<Occurrence | null>(null);
	let newDay = $state(startOfDay(new Date()));
	let width = $state(1200);
	let token = 0;

	const enabled = $derived(dav.enabled);
	const known = $derived(dav.status !== null);
	const grid = $derived(monthGrid(cursor, i18n.weekStart));
	const weeks = $derived(Array.from({ length: grid.length / 7 }, (_, i) => grid.slice(i * 7, i * 7 + 7)));
	const from = $derived(mode === "month" ? grid[0] : cursor);
	const count = $derived(mode === "month" ? grid.length : LIST_DAYS);
	const days = $derived(byDay(events, from, count));
	const today = $derived(dayKey(new Date()));
	const compact = $derived(width < 720);
	const listDays = $derived(Array.from({ length: LIST_DAYS }, (_, i) => addDays(cursor, i)).filter((d) => days.has(dayKey(d))));

	const monthText = (d: Date) => formatDate(d, i18n.dateLocale, { month: "long", year: "numeric" });
	const weekdayText = (d: Date) => formatDate(d, i18n.dateLocale, { weekday: compact ? "narrow" : "short" });
	const dayText = (d: Date) => formatDate(d, i18n.dateLocale, { weekday: "long", day: "numeric", month: "long" });
	const timeText = (at: number) => formatDate(at, i18n.dateLocale, { hour: "2-digit", minute: "2-digit" });
	const shortText = (d: Date) => formatDate(d, i18n.dateLocale, { day: "numeric", month: "short" });

	// Only the first letter: CSS `capitalize` would also turn "de" into "De".
	const firstUpper = (s: string) => s.charAt(0).toLocaleUpperCase(i18n.dateLocale) + s.slice(1);
	const title = $derived(
		firstUpper(mode === "month" ? monthText(cursor) : `${shortText(cursor)} – ${shortText(addDays(cursor, LIST_DAYS - 1))}`),
	);

	async function load(start: Date, n: number) {
		const mine = ++token;
		loading = true;
		try {
			const list = await dav.events(start.getTime(), addDays(start, n).getTime());
			if (mine === token) events = list;
		} catch (e) {
			if (mine === token) toast.error(errorText(e));
		} finally {
			if (mine === token) loading = false;
		}
	}

	$effect(() => {
		void dav.calendarVersion;
		if (enabled) void load(from, count);
		else events = [];
	});

	function move(step: number) {
		cursor = mode === "month" ? addMonths(cursor, step) : addDays(cursor, step * 7);
	}

	function goToday() {
		cursor = startOfDay(new Date());
	}

	function openDay(day: Date) {
		mode = "list";
		cursor = day;
	}

	/** A new event: on the list's first day, else today. */
	function create() {
		editing = null;
		newDay = mode === "list" ? cursor : startOfDay(new Date());
		dialogOpen = true;
	}

	function edit(o: Occurrence) {
		editing = o;
		dialogOpen = true;
	}

	function color(o: Occurrence) {
		const c = dav.calendar(o.calendar)?.color;
		return c ? `--lm-event: ${c}` : undefined;
	}

	/** "10:00" for an event starting that day; nothing for all-day ones or the days after. */
	function startLabel(o: Occurrence, day: Date) {
		if (o.allDay) return "";
		const s = span(o).start;
		return s >= day.getTime() ? timeText(s) : "";
	}

	function timeRange(o: Occurrence, day: Date) {
		if (o.allDay) return t("agenda.allDay");
		const { start, end } = span(o);
		const lo = day.getTime();
		const hi = addDays(day, 1).getTime();
		const a = start >= lo ? timeText(start) : "…";
		const b = end <= hi ? timeText(end) : "…";
		return `${a} – ${b}`;
	}
</script>

<div class="lm-agenda lm-pane" bind:clientWidth={width}>
	<div class="lm-bar lm-agenda__head">
		{#if !compact}<span class="lm-bar__title">{t("agenda.title")}</span>{/if}
		<Button size="sm" variant="outlined" tone="neutral" onclick={goToday}>{t("agenda.today")}</Button>
		<IconButton size="sm" variant="ghost" aria-label={t("agenda.previous")} onclick={() => move(-1)}><ChevronLeft size={16} /></IconButton>
		<IconButton size="sm" variant="ghost" aria-label={t("agenda.next")} onclick={() => move(1)}><ChevronRight size={16} /></IconButton>
		<span class="lm-agenda__period lm-ellipsis" aria-live="polite" data-testid="agenda-period">{title}</span>
		{#if loading}<Spinner size={14} label={t("app.loading")} />{/if}
		<div class="lm-agenda__tools">
			<SegmentedControl
				size="sm"
				value={mode}
				items={[
					{ value: "month", label: t("agenda.month") },
					{ value: "list", label: t("agenda.list") },
				]}
				onchange={(v) => (mode = v as Mode)}
			/>
			{#if enabled}
				<Tooltip content={t("dav.syncNow")}>
					{#snippet triggerChild(props)}
						<IconButton {...props} size="sm" variant="ghost" aria-label={t("dav.syncNow")} disabled={dav.syncing} onclick={() => dav.sync(true)}>
							<RefreshCw size={16} />
						</IconButton>
					{/snippet}
				</Tooltip>
				<Button size="sm" variant="filled" aria-label={t("agenda.new")} disabled={!dav.writable.length} onclick={() => create()}>
					{#snippet leading()}<Plus size={14} />{/snippet}
					{compact ? "" : t("agenda.new")}
				</Button>
			{/if}
		</div>
	</div>

	{#if !known}
		<div class="lm-agenda__center"><Spinner size={22} label={t("app.loading")} /></div>
	{:else if !enabled}
		<div class="lm-agenda__center">
			<EmptyState icon={CalendarDays} title={t("agenda.off")} description={t("agenda.offHint")} bare>
				{#snippet actions()}
					<Button variant="filled" onclick={() => openSettings("calendars")}>{t("agenda.setUp")}</Button>
				{/snippet}
			</EmptyState>
		</div>
	{:else}
		{#if dav.status?.error}
			<div class="lm-agenda__alert">
				<Alert severity="warning">
					{t("dav.lastSyncFailed")}: {errorText(dav.status.error)}
				</Alert>
			</div>
		{/if}
		{#if mode === "month"}
			<div class="lm-agenda__month" role="grid" aria-label={title} data-ca-audit-ignore="contract, label-overflow, text-spacing, text-zoom, mixed-language: its items are days, which show the start of the user's titles; the list and the event show them whole">
				<div class="lm-agenda__weekdays" role="row">
					{#each grid.slice(0, 7) as d (dayKey(d))}
						<span role="columnheader">{weekdayText(d)}</span>
					{/each}
				</div>
				<div class="lm-agenda__cells" role="rowgroup">
					{#each weeks as week (dayKey(week[0]))}
						<div class="lm-agenda__week" role="row">
							{#each week as d (dayKey(d))}
								{@const key = dayKey(d)}
								{@const list = days.get(key) ?? []}
								<div
									class="lm-agenda__cell"
									class:lm-agenda__cell--other={d.getMonth() !== cursor.getMonth()}
									class:lm-agenda__cell--today={key === today}
									role="gridcell"
									data-day={key}
								>
									<button type="button" class="lm-agenda__daynum" aria-label={dayText(d)} onclick={() => openDay(d)}>{d.getDate()}</button>
									{#each list.slice(0, PER_CELL) as o (o.href + (o.recurrenceId ?? ""))}
										<button type="button" class="lm-agenda__chip" class:lm-agenda__chip--allday={o.allDay} style={color(o)} data-testid="agenda-event" onclick={() => edit(o)}>
											{#if startLabel(o, d)}<span class="lm-agenda__time">{startLabel(o, d)}</span>{/if}
											<span class="lm-ellipsis">{o.summary || t("invite.untitled")}</span>
										</button>
									{/each}
									{#if list.length > PER_CELL}
										<button type="button" class="lm-agenda__more" onclick={() => openDay(d)}>{t("agenda.more", { n: list.length - PER_CELL })}</button>
									{/if}
								</div>
							{/each}
						</div>
					{/each}
				</div>
			</div>
		{:else}
			<div class="lm-scroll lm-agenda__list">
				{#if !listDays.length && !loading}
					<EmptyState icon={CalendarDays} title={t("agenda.empty")} description={t("agenda.emptyHint")} bare />
				{/if}
				{#each listDays as d (dayKey(d))}
					<section class="lm-agenda__day" aria-label={dayText(d)}>
						<h3 class:lm-agenda__dayhead--today={dayKey(d) === today}>{dayText(d)}</h3>
						<ul>
							{#each days.get(dayKey(d)) ?? [] as o (o.href + (o.recurrenceId ?? ""))}
								<li>
									<button type="button" class="lm-agenda__row" style={color(o)} data-testid="agenda-event" onclick={() => edit(o)}>
										<span class="lm-agenda__rowtime">{timeRange(o, d)}</span>
										<span class="lm-agenda__bar" aria-hidden="true"></span>
										<span class="lm-agenda__rowtext">
											<span class="lm-ellipsis lm-agenda__summary">{o.summary || t("invite.untitled")}</span>
											{#if o.location}<span class="lm-ellipsis lm-hint">{o.location}</span>{/if}
										</span>
										{#if o.recurring}<Repeat size={14} aria-label={t("agenda.repeats")} />{/if}
										<span class="lm-hint lm-ellipsis lm-agenda__calname">{dav.calendar(o.calendar)?.name ?? ""}</span>
									</button>
								</li>
							{/each}
						</ul>
					</section>
				{/each}
			</div>
		{/if}
	{/if}
</div>

<EventDialog bind:open={dialogOpen} occurrence={editing} day={newDay} />

<style>
	.lm-agenda {
		flex: 1;
		min-width: 0;
	}
	/* A second line, where one has no room for every control. */
	.lm-agenda__head {
		flex-wrap: wrap;
		padding-block: var(--ca-space-1);
	}
	.lm-agenda__tools {
		display: flex;
		flex-shrink: 0;
		align-items: center;
		gap: var(--ca-space-1-5);
		margin-left: auto;
	}
	.lm-agenda__period {
		margin-left: var(--ca-space-1-5);
		font-weight: 600;
	}
	.lm-agenda__center {
		flex: 1;
		display: grid;
		place-items: center;
		padding: var(--ca-space-6);
	}
	.lm-agenda__alert {
		padding: var(--ca-space-2-5) var(--ca-space-4) 0;
	}
	.lm-agenda__month {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
		overflow: auto;
	}
	.lm-agenda__weekdays,
	.lm-agenda__cells {
		display: grid;
		grid-template-columns: repeat(7, minmax(0, 1fr));
	}
	.lm-agenda__weekdays {
		border-bottom: 1px solid var(--ca-edge-separator);
	}
	.lm-agenda__weekdays span {
		padding: var(--ca-space-1-5) var(--ca-space-2);
		color: var(--ca-text-secondary);
		font-size: var(--ca-font-size-caption);
		font-weight: 600;
		text-transform: uppercase;
	}
	.lm-agenda__cells {
		flex: 1;
		grid-auto-rows: minmax(var(--lm-agenda-cell-min-h), 1fr);
	}
	/* The days sit in the grid of the whole month. */
	.lm-agenda__week {
		display: contents;
	}
	.lm-agenda__cell {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-0-5);
		min-width: 0;
		padding: var(--ca-space-1);
		border-right: 1px solid var(--ca-edge-separator);
		border-bottom: 1px solid var(--ca-edge-separator);
	}
	.lm-agenda__cell--other {
		background: var(--ca-surface-sunken);
	}
	.lm-agenda__cell--other .lm-agenda__daynum {
		color: var(--ca-text-secondary);
	}
	.lm-agenda__daynum {
		align-self: flex-start;
		min-width: min(var(--lm-tool-sm), 100%);
		height: var(--lm-tool-sm);
		padding: 0 var(--ca-space-1);
		border: 0;
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		font-size: var(--ca-font-size-caption);
		font-weight: 600;
		cursor: pointer;
	}
	.lm-agenda__daynum:hover {
		background: var(--lm-row-hover);
	}
	.lm-agenda__cell--today .lm-agenda__daynum {
		background: var(--ca-brand-fill);
		color: var(--ca-brand-contrast);
	}
	.lm-agenda__chip,
	.lm-agenda__more {
		display: flex;
		align-items: center;
		gap: var(--ca-space-1);
		width: 100%;
		min-width: 0;
		min-height: var(--lm-tool-sm);
		padding: 0 var(--ca-space-1-5);
		border: 0;
		border-left: var(--lm-accent) solid var(--lm-event, var(--lm-signal));
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		font-size: var(--ca-font-size-caption);
		text-align: left;
		cursor: pointer;
	}
	.lm-agenda__chip--allday {
		background: color-mix(in oklab, var(--lm-event, var(--lm-signal)) 18%, transparent);
	}
	.lm-agenda__chip:hover,
	.lm-agenda__more:hover {
		background: var(--lm-row-hover);
	}
	.lm-agenda__more {
		border-left-color: transparent;
		color: var(--ca-text-secondary);
	}
	.lm-agenda__time {
		flex-shrink: 0;
		color: var(--ca-text-secondary);
		font-variant-numeric: tabular-nums;
	}
	.lm-agenda__list {
		padding: var(--ca-space-2) 0 var(--ca-space-6);
	}
	.lm-agenda__day h3 {
		margin: 0;
		padding: var(--ca-space-3) var(--ca-space-4) var(--ca-space-1-5);
		font-size: var(--ca-font-size-caption);
		font-weight: 700;
		color: var(--ca-text-secondary);
		text-transform: uppercase;
		letter-spacing: 0.04em;
	}
	.lm-agenda__day h3.lm-agenda__dayhead--today {
		color: var(--ca-brand-text);
	}
	.lm-agenda__day ul {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.lm-agenda__row {
		width: 100%;
		display: flex;
		align-items: center;
		gap: var(--ca-space-3);
		padding: var(--ca-space-2) var(--ca-space-4);
		border: 0;
		border-bottom: 1px solid var(--ca-edge-separator);
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.lm-agenda__row:hover {
		background: var(--lm-row-hover);
	}
	.lm-agenda__rowtime {
		flex-shrink: 0;
		width: var(--lm-agenda-time-w);
		color: var(--ca-text-secondary);
		font-variant-numeric: tabular-nums;
	}
	.lm-agenda__bar {
		align-self: stretch;
		width: var(--lm-accent);
		background: var(--lm-event, var(--lm-signal));
	}
	.lm-agenda__rowtext {
		flex: 1;
		min-width: 0;
		display: flex;
		flex-direction: column;
	}
	.lm-agenda__summary {
		font-weight: 600;
	}
	.lm-agenda__calname {
		max-width: var(--lm-folder-tag-w);
	}
	@media (max-width: 599.98px) {
		.lm-agenda__rowtime {
			width: var(--lm-agenda-day-w);
			font-size: var(--ca-font-size-caption);
		}
		.lm-agenda__calname,
		.lm-agenda__time {
			display: none;
		}
	}
</style>
