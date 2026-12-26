import { describe, expect, test } from "bun:test";
import { addDays, byDay, dayKey, fieldsOf, inputOf, monthGrid, newFields, type Occurrence } from "./dav";

function occ(summary: string, start: string, end: string, allDay: boolean): Occurrence {
	const time = (local: string) => ({ utc: allDay ? null : new Date(local).getTime(), local, tz: null, allDay });
	return {
		calendar: "c",
		href: summary,
		uid: summary,
		recurrenceId: null,
		summary,
		location: null,
		description: null,
		start: time(start),
		end: time(end),
		allDay,
		recurring: false,
		status: null,
		organizer: null,
		attendees: 0,
	};
}

describe("agenda dates", () => {
	test("a month's grid starts on the Sunday on or before the 1st", () => {
		const grid = monthGrid(new Date(2026, 11, 17));
		expect(grid).toHaveLength(42);
		expect(grid[0].getDay()).toBe(0);
		expect(dayKey(grid[0])).toBe("2026-11-29");
		expect(grid.some((d) => dayKey(d) === "2026-12-31")).toBe(true);
		// From Monday: a month that starts on a Sunday has the week before it.
		expect(dayKey(monthGrid(new Date(2026, 11, 17), 1)[0])).toBe("2026-11-30");
		expect(dayKey(monthGrid(new Date(2026, 10, 1), 1)[0])).toBe("2026-10-26");
	});

	test("events fall on every day they cover", () => {
		const from = new Date(2026, 11, 1);
		const list = [
			occ("Recesso", "2026-12-02", "2026-12-04", true),
			occ("Reunião", "2026-12-03T10:00:00", "2026-12-03T11:00:00", false),
			occ("Plantão", "2026-12-03T22:00:00", "2026-12-04T00:00:00", false),
		];
		const days = byDay(list, from, 7);
		expect(days.get("2026-12-01")).toBeUndefined();
		expect(days.get("2026-12-02")?.map((o) => o.summary)).toEqual(["Recesso"]);
		// All-day first, then by start.
		expect(days.get("2026-12-03")?.map((o) => o.summary)).toEqual(["Recesso", "Reunião", "Plantão"]);
		// The all-day end is exclusive; ending at midnight is not the next day.
		expect(days.get("2026-12-04")).toBeUndefined();
	});

	test("the editor's fields round-trip", () => {
		const allDay = occ("Recesso", "2026-12-20", "2026-12-23", true);
		const f = fieldsOf(allDay);
		expect([f.startDate, f.endDate]).toEqual(["2026-12-20", "2026-12-22"]);
		expect(inputOf(f)).toEqual({ summary: "Recesso", location: null, description: null, allDay: true, start: "2026-12-20", end: "2026-12-22" });

		const timed = occ("Reunião", "2026-12-03T10:00:00", "2026-12-03T11:30:00", false);
		const g = fieldsOf(timed);
		expect([g.startDate, g.startTime, g.endTime]).toEqual(["2026-12-03", "10:00", "11:30"]);
		const input = inputOf({ ...g, location: "  Sala 2 " });
		if (typeof input === "string") throw new Error(input);
		expect(new Date(input.start).getTime()).toBe(new Date("2026-12-03T10:00:00").getTime());
		expect(input.location).toBe("Sala 2");
		expect(inputOf({ ...g, endTime: "09:00" })).toBe("order");
		expect(inputOf({ ...g, startDate: "" })).toBe("invalid");
	});

	test("new events start at the next hour today, at nine on other days", () => {
		const now = new Date(2026, 11, 7, 14, 25);
		expect(newFields(now, now).startTime).toBe("15:00");
		expect(newFields(addDays(now, 1), now).startTime).toBe("09:00");
		expect(newFields(new Date(2026, 11, 7, 23, 10), new Date(2026, 11, 7, 23, 10)).endTime).toBe("23:59");
	});
});
