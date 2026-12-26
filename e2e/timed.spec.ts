import { expect, test } from "@playwright/test";
import { alice, bob, findMessage, labelled, openFolder, openMessage, railButton, row, signIn, typeBody, typeDateTime, unique } from "./helpers";

// labels-snooze-schedule: labels, snooze and scheduled sending in the webmail.

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

test("a label is created from the picker, shown and searched, then deleted", async ({ page }) => {
	const subject = "Almoço sexta?";
	const name = unique("Projeto");
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);

	// L opens the picker; a new name offers to create the label.
	await page.keyboard.press("l");
	const picker = page.getByRole("dialog", { name: "Labels of the message" });
	await picker.getByRole("textbox", { name: "Find or create a label" }).fill(name);
	await picker.getByRole("button", { name: `Create label "${name}"` }).click();
	const editor = page.getByRole("dialog", { name: "New label" });
	await expect(editor.getByRole("textbox", { name: "Name" })).toHaveValue(name);
	await editor.getByRole("button", { name: "Create", exact: true }).click();
	await expect(editor).toHaveCount(0);

	// The chip shows on the row and in the reader; the label is listed beside the folders.
	await expect(row(page, "Inbox", subject)).toContainText(name);
	await expect(page.locator(".lm-reader__marks")).toContainText(name);
	const side = page.getByRole("list", { name: "Labels" });
	await expect(side.getByRole("button", { name, exact: true })).toBeVisible();

	// A click searches every folder with label:.
	await side.getByRole("button", { name, exact: true }).click();
	await expect(page.getByRole("combobox", { name: "Search mail" })).toHaveValue(new RegExp(`^label:"${name}" in:all$`));
	await expect(page.getByRole("option", { name: new RegExp(subject.replace("?", "\\?")) })).toBeVisible();

	// Deleting the label takes it off the message too.
	await side.getByRole("button", { name: `Actions for the label ${name}` }).click();
	await page.getByRole("menuitem", { name: "Delete" }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();
	await expect(side.getByRole("button", { name, exact: true })).toHaveCount(0);
	await expect(page.getByText(`Label "${name}" deleted.`)).toBeVisible();
});

test("a message is snoozed to the Snoozed folder and brought back", async ({ page }) => {
	const subject = "Almoço sexta?";
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);

	await page.keyboard.press("b");
	const dialog = page.getByRole("dialog", { name: "Snooze the message until" });
	// The wake time is kept by LowMail, and the dialog says so.
	await expect(dialog).toContainText("LowMail brings it back, not the mail server");
	await dialog.locator('[data-preset="tomorrowMorning"]').click();
	await expect(page.getByText(/^Snoozed until /).first()).toBeVisible();
	await expect(row(page, "Inbox", subject)).toHaveCount(0);

	// Created on first use, listed with the special folders.
	await openFolder(page, "Snoozed");
	const snoozed = row(page, "Snoozed", subject);
	await expect(snoozed).toBeVisible();
	await expect(snoozed).toContainText(/\d{2}:\d{2}/);

	await snoozed.click({ button: "right" });
	await page.getByRole("menuitem", { name: "Unsnooze now" }).click();
	await expect(page.getByText("Message back from snooze.")).toBeVisible();
	await expect(row(page, "Snoozed", subject)).toHaveCount(0);
	await openFolder(page, "Inbox");
	await findMessage(page, "Inbox", subject);
});

test("a scheduled message waits in Scheduled, can be moved and edited", async ({ page }) => {
	const subject = unique("Agendada");
	await railButton(page, "Compose").click();
	const to = page.getByRole("combobox", { name: "To" });
	await to.fill(bob.email);
	await to.press("Enter");
	await page.getByRole("textbox", { name: "Subject" }).fill(subject);
	await typeBody(page, "Mensagem para mais tarde.");

	await labelled(page, "Schedule send").click();
	await page.getByRole("menuitem", { name: "Pick a date and time…" }).click();
	const dialog = page.getByRole("dialog", { name: "Schedule send" });
	// On the web the rule is said plainly.
	await expect(dialog).toContainText("while you are signed in");
	const at = new Date(Date.now() + 3 * 86_400_000);
	at.setHours(10, 30, 0, 0);
	const when = dialog.getByRole("group", { name: "Pick a date and time" });
	// The picker starts a couple of hours ahead; then the test's own time.
	await expect(when.locator('[data-segment="minute"]')).toHaveText("00");
	await typeDateTime(when, at);
	await dialog.getByRole("button", { name: "Schedule", exact: true }).click();
	await expect(page.getByText(/^Scheduled for /)).toBeVisible();
	await expect(page.getByRole("region", { name: "New message" })).toHaveCount(0);

	// The virtual folder counts it and lists it with its time (en-US: 12-hour clock).
	const scheduledFolder = page.getByRole("button", { name: /^Scheduled\s+\d+$/ });
	await expect(scheduledFolder).toBeVisible();
	await scheduledFolder.click();
	const item = page.getByRole("list", { name: "Scheduled" }).getByRole("button", { name: new RegExp(subject) });
	await expect(item).toContainText(/10:30\sAM/);
	await item.click();

	await page.getByRole("button", { name: "Change time" }).click();
	await page.getByRole("dialog", { name: "Send the message at" }).locator('[data-preset="tomorrowAfternoon"]').click();
	await expect(page.getByText(/^Now scheduled for /)).toBeVisible();
	await expect(item).toContainText(/01:00\sPM/);

	// Editing takes it out of the schedule and back to the editor, intact.
	await page.getByRole("button", { name: "Edit (cancel scheduling)" }).click();
	await expect(page.getByRole("region", { name: "New message" })).toBeVisible();
	await expect(page.getByRole("textbox", { name: "Subject" })).toHaveValue(subject);
	await expect(page.getByRole("button", { name: /^Remove (Bob|bob@lowmail\.test)$/ })).toBeVisible();
	// With the keyboard: the notices of the last steps lie over the button for a while.
	await labelled(page, "Discard").press("Enter");
	await page.getByRole("alertdialog").getByRole("button", { name: "Discard" }).click();
	await expect(page.getByRole("region", { name: "New message" })).toHaveCount(0);
	await expect(page.getByRole("list", { name: "Scheduled" }).getByRole("button", { name: new RegExp(subject) })).toHaveCount(0);
});
