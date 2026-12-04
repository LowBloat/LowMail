/**
 * unified-followup: the choices of "Remind me if nobody replies" in the
 * editor and the order of the Follow up list. Pure functions, tested in
 * followup.test.ts.
 */
import type { PresetId } from "./timing";
import type { FollowUpAsk, FollowUpItem } from "./types";

export const DAY_MS = 24 * 3_600_000;
/** The days offered in the editor; "custom" asks for a date and time. */
export const FOLLOW_UP_DAYS = [1, 3, 7] as const;
/** The times offered by "Remind me about this" and the editor's own date. */
export const FOLLOW_UP_PRESETS: PresetId[] = ["laterToday", "tomorrowMorning", "mondayMorning"];

export type FollowUpChoice = "off" | `${(typeof FOLLOW_UP_DAYS)[number]}` | "custom";

/** What the editor's menu shows for a draft's reminder. */
export function choiceOf(ask: FollowUpAsk | null | undefined): FollowUpChoice {
	if (!ask) return "off";
	if (ask.at !== undefined && ask.at !== null) return "custom";
	const days = (ask.afterMs ?? 0) / DAY_MS;
	return (FOLLOW_UP_DAYS as readonly number[]).includes(days) ? (`${days}` as FollowUpChoice) : "custom";
}

/** The reminder for a choice of days, counted from when the message goes out
 * (a message held to undo sending or scheduled counts from its sending). */
export function afterDays(days: number): FollowUpAsk {
	return { afterMs: days * DAY_MS };
}

/** Due reminders first (the oldest first), then the ones waiting, soonest first. */
export function sortItems(list: FollowUpItem[]): FollowUpItem[] {
	return [...list].sort((a, b) => Number(b.due) - Number(a.due) || a.dueAt - b.dueAt);
}

/** Reminders in the Follow up list now. */
export const dueCount = (list: FollowUpItem[]) => list.filter((i) => i.due).length;
