import { describe, expect, test } from "bun:test";
import { describeRecurrence, describeWhen, instantOf, zoneOffset } from "./invite-time";
import type { EventTime, Recurrence } from "./types";

const time = (local: string, tz: string | null, utc: number | null = null): EventTime => ({ local, tz, utc, allDay: false });
const day = (local: string): EventTime => ({ local, tz: null, utc: null, allDay: true });

describe("invitation times", () => {
	test("zones Intl knows", () => {
		expect(zoneOffset("America/Sao_Paulo", Date.UTC(2026, 11, 10))).toBe(-3 * 3_600_000);
		expect(zoneOffset("America/New_York", Date.UTC(2026, 6, 1))).toBe(-4 * 3_600_000);
		expect(zoneOffset("Not/AZone", 0)).toBeNull();
		// No VTIMEZONE in the invitation: the zone is read by name.
		expect(instantOf(time("2026-12-10T10:00:00", "America/New_York"))).toBe(Date.UTC(2026, 11, 10, 15));
		expect(instantOf(time("2026-07-01T10:00:00", "America/New_York"))).toBe(Date.UTC(2026, 6, 1, 14));
		// The engine's instant wins.
		expect(instantOf(time("2026-12-10T10:00:00", "Custom", 42))).toBe(42);
		expect(instantOf(day("2026-12-10"))).toBeNull();
	});

	test("in the user's zone, with the organizer's when it differs", () => {
		const start = time("2026-12-10T10:00:00", "America/New_York", Date.UTC(2026, 11, 10, 15));
		const end = time("2026-12-10T11:00:00", "America/New_York", Date.UTC(2026, 11, 10, 16));
		const when = describeWhen(start, end, "en-US", "America/Sao_Paulo");
		expect(when.text).toContain("12:00");
		expect(when.text).toContain("1:00 PM");
		expect(when.original).toContain("10:00");
		expect(when.original).toContain("America/New York");
		// Same zone: nothing more to say.
		expect(describeWhen(start, end, "en-US", "America/New_York").original).toBeNull();
		// UTC is not the organizer's zone.
		expect(describeWhen(time("2026-12-10T15:00:00", "UTC", Date.UTC(2026, 11, 10, 15)), null, "en-US", "America/Sao_Paulo").original).toBeNull();
	});

	test("all-day events end the day before DTEND", () => {
		expect(describeWhen(day("2026-12-24"), day("2026-12-25"), "en-US").text).toBe("Thu, Dec 24, 2026");
		const span = describeWhen(day("2026-12-24"), day("2027-01-02"), "en-US").text;
		expect(span).toContain("Dec 24");
		expect(span).toContain("Jan 1");
		expect(describeWhen(day("2026-12-24"), null, "pt-BR").text).toContain("24");
	});
});

describe("recurrence summary", () => {
	const keys: Record<string, string> = {
		"invite.repeat.weekly": "Weekly",
		"invite.repeat.every.monthly": "Every {n} months",
		"invite.repeat.onDays": "on {days}",
		"invite.repeat.nthDay": "the {nth} {day}",
		"invite.repeat.last": "last",
		"invite.repeat.times": "{n} times",
		"invite.repeat.until": "until {date}",
	};
	const t = (key: string, vars?: Record<string, string | number>) => (keys[key] ?? key).replace(/\{(\w+)\}/g, (_, k) => String(vars?.[k]));
	const rule = (r: Partial<Recurrence>): Recurrence => ({ freq: "weekly", interval: 1, count: null, until: null, byDay: [], byMonthDay: [], byMonth: [], rule: "", ...r });

	test("reads like a sentence", () => {
		expect(describeRecurrence(rule({ byDay: ["MO", "WE", "FR"], count: 24 }), t, "en-US")).toBe("Weekly, on Monday, Wednesday, and Friday, 24 times");
		expect(describeRecurrence(rule({ freq: "monthly", interval: 2, byDay: ["-1FR"], until: "2027-06-30" }), t, "en-US")).toBe(
			"Every 2 months, on the last Friday, until Jun 30, 2027",
		);
		expect(describeRecurrence(rule({ freq: "secondly", rule: "FREQ=SECONDLY" }), t, "en-US")).toBe("FREQ=SECONDLY");
	});
});
