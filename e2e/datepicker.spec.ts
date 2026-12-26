import { expect, test, type Locator, type Page } from "@playwright/test";
import { alice, findMessage, labelled, openMessage, rail, signIn } from "./helpers";

// The calendar of a date picker is as wide as its month, not as the window
// (codeatlasdev/ui#2930, worked around in src/app.css).

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

const width = async (l: Locator) => (await l.boundingBox())!.width;

/** Opens the calendar of a date field, checks its width and closes it. */
async function expectMonthWide(page: Page, dialog: Locator, field: string) {
	await dialog.getByRole("group", { name: field }).getByRole("button", { name: "Open calendar" }).click();
	const calendar = page.getByRole("dialog", { name: field, exact: true });
	const month = calendar.getByRole("grid");
	await expect(month).toBeVisible();
	// The calendar grows as it opens, so its size is polled. Around the month there is only the padding.
	await expect.poll(async () => (await width(calendar)) - (await width(month)), { message: `room beside the month of "${field}"` }).toBeLessThan(32);
	// Neither is a week cut to get there.
	await expect(month.getByRole("columnheader")).toHaveCount(7);
	await expect(month.getByRole("columnheader").last()).toBeInViewport({ ratio: 1 });
	await expect(calendar.getByRole("button", { name: "Next month" })).toBeInViewport({ ratio: 1 });
	const day = month.getByRole("button").first();
	await expect.poll(async () => Math.round((await width(month)) / (await width(day)))).toBe(7);
	await page.keyboard.press("Escape");
	await expect(calendar).toHaveCount(0);
}

async function checkPickers(page: Page) {
	// Two fields side by side, in a grid.
	await labelled(rail(page), "Agenda").click();
	await page.getByRole("button", { name: "New event" }).click();
	const event = page.getByRole("dialog", { name: "New event" });
	await expectMonthWide(page, event, "Starts");
	await expectMonthWide(page, event, "Ends");
	await event.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect(event).toHaveCount(0);

	// One field on its own, with a time.
	await labelled(rail(page), "Mail").click();
	const subject = "Almoço sexta?";
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);
	await page.keyboard.press("b");
	await expectMonthWide(page, page.getByRole("dialog", { name: "Snooze the message until" }), "Pick a date and time");
}

test.describe("on a laptop", () => {
	test.use({ viewport: { width: 1366, height: 768 } });

	test("the calendar of a date picker is as wide as its month", async ({ page }) => {
		await checkPickers(page);
	});
});

test.describe("in a narrow window", () => {
	test.use({ viewport: { width: 360, height: 740 } });

	test("the calendar of a date picker is as wide as its month", async ({ page }) => {
		await checkPickers(page);
	});
});

test.describe("on a small phone", () => {
	test.use({ viewport: { width: 360, height: 740 }, hasTouch: true, isMobile: true });

	test("the calendar of a date picker is as wide as its month", async ({ page }) => {
		await checkPickers(page);
	});
});
