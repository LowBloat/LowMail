/**
 * Times offered for snoozing a message and for scheduling a send ("tomorrow
 * morning"...), and the `datetime-local` value helpers of the custom picker.
 * Pure functions over the local clock, so they can be tested.
 */

export type PresetId = "laterToday" | "tomorrowMorning" | "tomorrowAfternoon" | "thisWeekend" | "nextWeek" | "mondayMorning";

export interface TimePreset {
	id: PresetId;
	/** Milliseconds since the epoch. */
	at: number;
}

export const MORNING = 8;
export const AFTERNOON = 13;
export const EVENING = 18;
const WEEKEND_HOUR = 9;
/** "Later today" makes sense only with this many hours left. */
const LATER_TODAY_MIN_HOURS = 1;

function at(base: Date, dayOffset: number, hour: number): number {
	return new Date(base.getFullYear(), base.getMonth(), base.getDate() + dayOffset, hour, 0, 0, 0).getTime();
}

/** Days from `now` to the next `weekday` (0 = Sunday), never 0. */
function daysUntil(now: Date, weekday: number): number {
	return ((weekday - now.getDay() + 7) % 7) || 7;
}

export function presetTime(id: PresetId, now = new Date()): number | null {
	switch (id) {
		case "laterToday": {
			const t = at(now, 0, EVENING);
			return t - now.getTime() >= LATER_TODAY_MIN_HOURS * 3_600_000 ? t : null;
		}
		case "tomorrowMorning":
			return at(now, 1, MORNING);
		case "tomorrowAfternoon":
			return at(now, 1, AFTERNOON);
		case "thisWeekend": {
			// Saturday morning, unless the weekend already started.
			const day = now.getDay();
			if (day === 6 || day === 0) return null;
			return at(now, daysUntil(now, 6), WEEKEND_HOUR);
		}
		case "nextWeek":
		case "mondayMorning":
			return at(now, daysUntil(now, 1), MORNING);
	}
}

/** The presets that apply now, in order, without duplicates of the same time. */
export function presets(ids: PresetId[], now = new Date()): TimePreset[] {
	const out: TimePreset[] = [];
	for (const id of ids) {
		const time = presetTime(id, now);
		if (time !== null && !out.some((p) => p.at === time)) out.push({ id, at: time });
	}
	return out;
}

export const SNOOZE_PRESETS: PresetId[] = ["laterToday", "tomorrowMorning", "thisWeekend", "nextWeek"];
export const SCHEDULE_PRESETS: PresetId[] = ["tomorrowMorning", "tomorrowAfternoon", "mondayMorning"];

const pad = (n: number) => String(n).padStart(2, "0");

/** A `datetime-local` value for `ms` in local time. */
export function toLocalInput(ms: number): string {
	const d = new Date(ms);
	return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** Milliseconds since the epoch of a `datetime-local` value, or `null`. */
export function fromLocalInput(value: string): number | null {
	const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/.exec(value);
	if (!m) return null;
	const [y, mo, d, h, mi] = m.slice(1).map(Number);
	const date = new Date(y, mo - 1, d, h, mi, 0, 0);
	return date.getMonth() === mo - 1 && date.getDate() === d ? date.getTime() : null;
}

/** A sensible default for the custom picker: the next full hour, an hour on. */
export function defaultCustom(now = new Date()): number {
	const d = new Date(now.getFullYear(), now.getMonth(), now.getDate(), now.getHours() + 2, 0, 0, 0);
	return d.getTime();
}
