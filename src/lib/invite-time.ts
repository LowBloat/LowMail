/**
 * Times of calendar invitations (calendar.rs `EventTime`): the engine gives
 * the instant when the invitation describes its time zone; otherwise the
 * zone is looked up by name with Intl, and floating times are read in the
 * user's own zone. Dates of all-day events end the day before DTEND.
 */
import type { EventTime, Recurrence } from "./types";

type Translate = (key: string, vars?: Record<string, string | number>) => string;

const WALL = /^(\d{4})-(\d{2})-(\d{2})(?:T(\d{2}):(\d{2})(?::(\d{2}))?)?$/;

/** The wall-clock time as if it were UTC, in milliseconds. */
function wallMs(local: string): number | null {
	const m = WALL.exec(local);
	if (!m) return null;
	return Date.UTC(+m[1], +m[2] - 1, +m[3], +(m[4] ?? 0), +(m[5] ?? 0), +(m[6] ?? 0));
}

/** The offset of `zone` at `ms`, in milliseconds; null for zones Intl does not know. */
export function zoneOffset(zone: string, ms: number): number | null {
	try {
		const parts = new Intl.DateTimeFormat("en-US", {
			timeZone: zone,
			hourCycle: "h23",
			year: "numeric",
			month: "2-digit",
			day: "2-digit",
			hour: "2-digit",
			minute: "2-digit",
			second: "2-digit",
		}).formatToParts(new Date(ms));
		const get = (type: string) => Number(parts.find((p) => p.type === type)?.value ?? 0);
		const wall = Date.UTC(get("year"), get("month") - 1, get("day"), get("hour") % 24, get("minute"), get("second"));
		return wall - Math.floor(ms / 1000) * 1000;
	} catch {
		return null;
	}
}

/** The instant of a time; null for dates. Times in a zone Intl does not
 * know, and floating times, are read in the user's zone. */
export function instantOf(time: EventTime): number | null {
	if (time.allDay) return null;
	if (time.utc !== null) return time.utc;
	const wall = wallMs(time.local);
	if (wall === null) return null;
	if (time.tz) {
		const first = zoneOffset(time.tz, wall);
		if (first !== null) {
			const guess = wall - first;
			const second = zoneOffset(time.tz, guess) ?? first;
			return wall - second;
		}
	}
	const m = WALL.exec(time.local)!;
	return new Date(+m[1], +m[2] - 1, +m[3], +(m[4] ?? 0), +(m[5] ?? 0), +(m[6] ?? 0)).getTime();
}

/** A date of an all-day event, as a local Date at noon (safe from DST). */
function dayOf(local: string, shift = 0): Date | null {
	const m = WALL.exec(local);
	if (!m) return null;
	return new Date(+m[1], +m[2] - 1, +m[3] + shift, 12);
}

function range(fmt: Intl.DateTimeFormat, a: Date, b: Date): string {
	try {
		return fmt.formatRange(a, b);
	} catch {
		return `${fmt.format(a)} – ${fmt.format(b)}`;
	}
}

const DAY: Intl.DateTimeFormatOptions = { weekday: "short", day: "numeric", month: "short", year: "numeric" };
const TIME: Intl.DateTimeFormatOptions = { ...DAY, hour: "2-digit", minute: "2-digit" };

export interface When {
	/** In the user's zone. */
	text: string;
	/** As the organizer wrote it, when the zone differs from the user's. */
	original: string | null;
}

/** "Thu, Dec 10, 2026, 14:00 – 15:00", plus the time in the event's zone when it differs. */
export function describeWhen(start: EventTime, end: EventTime | null, locale: string, userZone?: string): When {
	const zone = userZone ?? Intl.DateTimeFormat().resolvedOptions().timeZone;
	if (start.allDay) {
		const first = dayOf(start.local);
		if (!first) return { text: start.local, original: null };
		const fmt = new Intl.DateTimeFormat(locale, DAY);
		// DTEND of an all-day event is the day after the last one.
		const last = end?.allDay ? dayOf(end.local, -1) : null;
		const text = last && last.getTime() > first.getTime() ? range(fmt, first, last) : fmt.format(first);
		return { text, original: null };
	}
	const from = instantOf(start);
	if (from === null) return { text: start.local, original: null };
	const to = end ? instantOf(end) : null;
	const floating = !start.tz || (start.utc === null && zoneOffset(start.tz, from) === null);
	const fmt = new Intl.DateTimeFormat(locale, { ...TIME, timeZone: floating ? undefined : zone });
	const text = to !== null && to > from ? range(fmt, new Date(from), new Date(to)) : fmt.format(new Date(from));
	let original: string | null = null;
	if (!floating && start.tz && start.tz !== "UTC") {
		const there = new Intl.DateTimeFormat(locale, { ...TIME, timeZone: start.tz });
		const theirs = to !== null && to > from ? range(there, new Date(from), new Date(to)) : there.format(new Date(from));
		if (theirs !== text) original = `${theirs} (${start.tz.replace(/_/g, " ")})`;
	}
	return { text, original };
}

const DAYS = ["SU", "MO", "TU", "WE", "TH", "FR", "SA"];

function weekday(code: string, locale: string, style: "short" | "long"): string {
	const i = DAYS.indexOf(code);
	if (i < 0) return code;
	// 2023-01-01 was a Sunday.
	return new Intl.DateTimeFormat(locale, { weekday: style, timeZone: "UTC" }).format(new Date(Date.UTC(2023, 0, 1 + i)));
}

function list(items: string[], locale: string): string {
	try {
		return new Intl.ListFormat(locale, { style: "long", type: "conjunction" }).format(items);
	} catch {
		return items.join(", ");
	}
}

/** "Weekly on Monday, Wednesday and Friday, 24 times". */
export function describeRecurrence(r: Recurrence, t: Translate, locale: string): string {
	const freq = ["daily", "weekly", "monthly", "yearly"].includes(r.freq) ? r.freq : null;
	if (!freq) return r.rule;
	const parts: string[] = [r.interval > 1 ? t(`invite.repeat.every.${freq}`, { n: r.interval }) : t(`invite.repeat.${freq}`)];
	if (r.byDay.length) {
		const days = r.byDay.map((d) => {
			const m = /^([+-]?\d+)?([A-Z]{2})$/.exec(d.toUpperCase());
			if (!m) return d;
			const name = weekday(m[2], locale, "long");
			if (!m[1]) return name;
			const nth = Number(m[1]);
			const ordinal = nth === -1 ? t("invite.repeat.last") : nth >= 1 && nth <= 4 ? t(`invite.repeat.nth${nth}`) : String(nth);
			return t("invite.repeat.nthDay", { nth: ordinal, day: name });
		});
		parts.push(t("invite.repeat.onDays", { days: list(days, locale) }));
	}
	if (r.byMonthDay.length) {
		const days = r.byMonthDay.map((d) => (d === -1 ? t("invite.repeat.lastDay") : String(d)));
		parts.push(t("invite.repeat.onMonthDays", { days: list(days, locale) }));
	}
	if (r.count) parts.push(t("invite.repeat.times", { n: r.count }));
	if (r.until) {
		const day = dayOf(r.until);
		if (day) parts.push(t("invite.repeat.until", { date: new Intl.DateTimeFormat(locale, { day: "numeric", month: "short", year: "numeric" }).format(day) }));
	}
	return parts.join(", ");
}
