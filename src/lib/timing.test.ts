import { describe, expect, test } from "bun:test";
import { SCHEDULE_PRESETS, SNOOZE_PRESETS, defaultCustom, fromLocalInput, presetTime, presets, toLocalInput } from "./timing";

// Wednesday 2026-03-04 10:30 local time.
const wed = new Date(2026, 2, 4, 10, 30);
const local = (ms: number | null) => (ms === null ? null : toLocalInput(ms));

describe("presets", () => {
	test("snooze times on a weekday morning", () => {
		expect(presets(SNOOZE_PRESETS, wed).map((p) => [p.id, local(p.at)])).toEqual([
			["laterToday", "2026-03-04T18:00"],
			["tomorrowMorning", "2026-03-05T08:00"],
			["thisWeekend", "2026-03-07T09:00"],
			["nextWeek", "2026-03-09T08:00"],
		]);
	});

	test("later today needs time left, the weekend is skipped on weekends", () => {
		expect(presetTime("laterToday", new Date(2026, 2, 4, 17, 30))).toBeNull();
		const saturday = new Date(2026, 2, 7, 11, 0);
		expect(presetTime("thisWeekend", saturday)).toBeNull();
		expect(local(presetTime("nextWeek", saturday))).toBe("2026-03-09T08:00");
		// On a Monday, "next week" is the Monday after.
		expect(local(presetTime("mondayMorning", new Date(2026, 2, 9, 7, 0)))).toBe("2026-03-16T08:00");
	});

	test("schedule presets", () => {
		expect(presets(SCHEDULE_PRESETS, wed).map((p) => local(p.at))).toEqual(["2026-03-05T08:00", "2026-03-05T13:00", "2026-03-09T08:00"]);
		// Sunday: tomorrow morning is Monday morning, offered once.
		expect(presets(SCHEDULE_PRESETS, new Date(2026, 2, 8, 20, 0)).map((p) => p.id)).toEqual(["tomorrowMorning", "tomorrowAfternoon"]);
	});

	test("month and year ends roll over", () => {
		expect(local(presetTime("tomorrowMorning", new Date(2026, 11, 31, 22, 0)))).toBe("2027-01-01T08:00");
	});
});

describe("custom picker values", () => {
	test("round trip in local time", () => {
		const ms = new Date(2026, 6, 9, 7, 5).getTime();
		expect(toLocalInput(ms)).toBe("2026-07-09T07:05");
		expect(fromLocalInput("2026-07-09T07:05")).toBe(ms);
	});

	test("bad values", () => {
		expect(fromLocalInput("")).toBeNull();
		expect(fromLocalInput("2026-02-30T10:00")).toBeNull();
		expect(fromLocalInput("tomorrow")).toBeNull();
	});

	test("default is a full hour ahead", () => {
		expect(local(defaultCustom(wed))).toBe("2026-03-04T12:00");
	});
});
