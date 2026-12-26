/**
 * dav: calendars and contacts on a CalDAV/CardDAV server (internal/dav).
 * The types of `dav.*` and `agenda.*`, and the date arithmetic of the
 * Agenda (pure, tested in dav.test.ts). Days are the user's local days.
 */
import { instantOf } from "./invite-time";
import type { Address, EventTime } from "./types";

export interface DavSettings {
	/** `null`: on when the web server offers a server. */
	enabled: boolean | null;
	url: string;
	username: string;
	addressBook: string | null;
	hiddenCalendars: string[];
	defaultCalendar: string | null;
}

export interface DavCollection {
	href: string;
	name: string;
	color: string | null;
	readonly: boolean;
	shown: boolean;
}

export interface DavStatus {
	available: boolean;
	enabled: boolean;
	settings: DavSettings;
	defaultUsername: string;
	serverUrl: string | null;
	allowPrivate: boolean;
	connected: boolean;
	addressBooks: DavCollection[];
	calendars: DavCollection[];
	linkedBook: string | null;
	lastSync: number | null;
	syncing: boolean;
	error: { kind: string; message: string; detail?: string } | null;
	conflicts: number;
	cards: number;
}

/** One occurrence of an event (internal/dav `Occurrence`). */
export interface Occurrence {
	calendar: string;
	href: string;
	uid: string;
	recurrenceId: string | null;
	summary: string;
	location: string | null;
	description: string | null;
	start: EventTime;
	/** All-day: the day after the last one. */
	end: EventTime;
	allDay: boolean;
	recurring: boolean;
	status: string | null;
	organizer: Address | null;
	attendees: number;
}

/** What became of an invitation in the calendar. */
export type CalendarOutcome = { type: "saved"; calendar: string } | { type: "removed" } | { type: "unchanged" } | { type: "failed"; message: string };

/** What `agenda.save` takes (internal/dav `EventInput`). */
export interface EventInput {
	summary: string;
	location: string | null;
	description: string | null;
	allDay: boolean;
	/** All-day: `YYYY-MM-DD`; else an instant (ISO). */
	start: string;
	/** All-day: the last day, included. */
	end: string;
}

/** The fields of the event editor: local dates and times. */
export interface EventFields {
	summary: string;
	location: string;
	description: string;
	allDay: boolean;
	/** `YYYY-MM-DD` */
	startDate: string;
	/** `HH:MM` */
	startTime: string;
	endDate: string;
	endTime: string;
}

const DAY_MS = 86_400_000;
const DATE = /^(\d{4})-(\d{2})-(\d{2})/;

function pad(n: number) {
	return String(n).padStart(2, "0");
}

/** `YYYY-MM-DD` of a local day. */
export function dayKey(d: Date): string {
	return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

/** Local midnight of `YYYY-MM-DD`. */
export function parseDay(key: string): Date | null {
	const m = DATE.exec(key);
	return m ? new Date(+m[1], +m[2] - 1, +m[3]) : null;
}

export function startOfDay(d: Date): Date {
	return new Date(d.getFullYear(), d.getMonth(), d.getDate());
}

export function addDays(d: Date, n: number): Date {
	return new Date(d.getFullYear(), d.getMonth(), d.getDate() + n);
}

export function addMonths(d: Date, n: number): Date {
	return new Date(d.getFullYear(), d.getMonth() + n, 1);
}

/** The 42 days of a month's grid, from the first day of the week (0: Sunday) on or before the 1st. */
export function monthGrid(month: Date, weekStart = 0): Date[] {
	const first = new Date(month.getFullYear(), month.getMonth(), 1);
	const start = addDays(first, -((first.getDay() - weekStart + 7) % 7));
	return Array.from({ length: 42 }, (_, i) => addDays(start, i));
}

/** Where an occurrence is on the local timeline, in milliseconds. */
export function span(o: Occurrence): { start: number; end: number } {
	if (o.allDay) {
		const s = parseDay(o.start.local)?.getTime() ?? 0;
		const e = parseDay(o.end.local)?.getTime() ?? s + DAY_MS;
		return { start: s, end: Math.max(e, s + 1) };
	}
	const s = instantOf(o.start) ?? 0;
	const e = instantOf(o.end) ?? s;
	return { start: s, end: Math.max(e, s) };
}

/** The occurrences of each local day from `from`, for `days` days: an event
 * spanning several days is on each of them. All-day events first, then by
 * start. */
export function byDay(list: Occurrence[], from: Date, days: number): Map<string, Occurrence[]> {
	const out = new Map<string, Occurrence[]>();
	const sorted = [...list].sort((a, b) => Number(b.allDay) - Number(a.allDay) || span(a).start - span(b).start || a.summary.localeCompare(b.summary));
	for (let i = 0; i < days; i++) {
		const day = addDays(from, i);
		const lo = day.getTime();
		const hi = addDays(day, 1).getTime();
		const here = sorted.filter((o) => {
			const s = span(o);
			// A timed event ending at midnight is not on the next day.
			return s.start < hi && (s.end > lo || (s.end === s.start && s.start >= lo));
		});
		if (here.length) out.set(dayKey(day), here);
	}
	return out;
}

/** The editor's fields for an occurrence. */
export function fieldsOf(o: Occurrence): EventFields {
	const base = { summary: o.summary, location: o.location ?? "", description: o.description ?? "", allDay: o.allDay };
	if (o.allDay) {
		const start = parseDay(o.start.local) ?? new Date();
		const after = parseDay(o.end.local) ?? addDays(start, 1);
		const last = addDays(after, -1) < start ? start : addDays(after, -1);
		return { ...base, startDate: dayKey(start), startTime: "09:00", endDate: dayKey(last), endTime: "10:00" };
	}
	const s = new Date(span(o).start);
	const e = new Date(span(o).end);
	return {
		...base,
		startDate: dayKey(s),
		startTime: `${pad(s.getHours())}:${pad(s.getMinutes())}`,
		endDate: dayKey(e),
		endTime: `${pad(e.getHours())}:${pad(e.getMinutes())}`,
	};
}

/** Fields for a new event on `day` (the next full hour when it is today). */
export function newFields(day: Date, now = new Date()): EventFields {
	const today = dayKey(day) === dayKey(now);
	const hour = today ? Math.min(now.getHours() + 1, 23) : 9;
	const end = Math.min(hour + 1, 23);
	return {
		summary: "",
		location: "",
		description: "",
		allDay: false,
		startDate: dayKey(day),
		startTime: `${pad(hour)}:00`,
		endDate: dayKey(day),
		endTime: `${pad(end)}:${end === hour ? "59" : "00"}`,
	};
}

function localInstant(date: string, time: string): number | null {
	const d = parseDay(date);
	const m = /^(\d{2}):(\d{2})$/.exec(time);
	if (!d || !m) return null;
	return new Date(d.getFullYear(), d.getMonth(), d.getDate(), +m[1], +m[2]).getTime();
}

/** The editor's fields as `agenda.save` takes them; `"order"` when it ends
 * before it starts, `"invalid"` for missing dates. */
export function inputOf(f: EventFields): EventInput | "invalid" | "order" {
	const text = { summary: f.summary.trim(), location: f.location.trim() || null, description: f.description.trim() || null };
	if (f.allDay) {
		const s = parseDay(f.startDate);
		const e = parseDay(f.endDate);
		if (!s || !e) return "invalid";
		if (e < s) return "order";
		return { ...text, allDay: true, start: dayKey(s), end: dayKey(e) };
	}
	const s = localInstant(f.startDate, f.startTime);
	const e = localInstant(f.endDate, f.endTime);
	if (s === null || e === null) return "invalid";
	if (e < s) return "order";
	return { ...text, allDay: false, start: new Date(s).toISOString(), end: new Date(e).toISOString() };
}
