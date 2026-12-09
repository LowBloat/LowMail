import { expect, test, type Page } from "@playwright/test";
import { alice, bob, findMessage, moreAction, openFolder, openMessage, railButton, row, signIn, typeBody, unique } from "./helpers";

// unified-followup: follow-up reminders in the webmail (the merged
// "All inboxes" is desktop only, so the web does not offer it).

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

/** The "Follow up" entry of the folder list (shown once there is a reminder). */
function followUpFolder(page: Page) {
	return page.getByTestId("followup-folder");
}

function followUpRow(page: Page, subject: string) {
	return page.getByTestId("followup-row").filter({ hasText: subject });
}

const pad = (n: number) => String(n).padStart(2, "0");
const localInput = (d: Date) => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;

test("the web has no merged inbox", async ({ page }) => {
	await expect(page.getByRole("button", { name: "All inboxes" })).toHaveCount(0);
});

test("a reminder set in the editor waits in Follow up until cancelled", async ({ page }) => {
	const subject = unique("Cobrança");
	await railButton(page, "Compose").click();
	const to = page.getByRole("combobox", { name: "To" });
	await to.fill(bob.email);
	await to.press("Enter");
	await page.getByRole("textbox", { name: "Subject" }).fill(subject);
	await typeBody(page, "Você recebeu o relatório?");

	// "Remind me if nobody replies": 3 days; the menu states the web's rule.
	await page.getByTestId("compose-followup").click();
	await expect(page.getByRole("menu")).toContainText("Checked while you are signed in.");
	// Radio menus stay open after a pick.
	const choice = page.getByRole("menuitemradio", { name: "In 3 days" });
	await choice.click();
	await expect(choice).toHaveAttribute("aria-checked", "true");
	await page.keyboard.press("Escape");
	await expect(page.getByRole("menu")).toHaveCount(0);

	await page.getByRole("button", { name: "Send", exact: true }).click();
	// Undo send holds the message for 10 s by default before it goes out.
	await expect(page.getByText("Message sent.")).toBeVisible({ timeout: 30_000 });

	// The reminder is listed, waiting (no reply yet, nothing due).
	await expect(followUpFolder(page)).toBeVisible();
	await followUpFolder(page).click();
	await expect(page.getByRole("note").filter({ hasText: "while you are signed in" })).toBeVisible();
	const item = followUpRow(page, subject);
	await expect(item).toBeVisible();
	await expect(item).toContainText(`To ${bob.email}`);
	await expect(page.getByRole("list", { name: "Waiting" }).getByTestId("followup-row").filter({ hasText: subject })).toBeVisible();

	await item.click();
	const detail = page.getByRole("region", { name: subject });
	await expect(detail).toContainText("No reply yet");
	await detail.getByRole("button", { name: "Cancel reminder" }).click();
	await expect(followUpRow(page, subject)).toHaveCount(0);
});

test("a message is kept in place and comes back in Follow up", async ({ page }) => {
	const subject = "Almoço sexta?";
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);

	await moreAction(page, "Remind me about this");
	const dialog = page.getByRole("dialog", { name: "Remind me about the message" });
	await expect(dialog).toContainText("while you are signed in");
	await dialog.locator('[data-preset="tomorrowMorning"]').click();
	await expect(page.getByText(/^You'll be reminded /)).toBeVisible();
	// Not moved: still in the Inbox.
	await expect(row(page, "Inbox", subject)).toBeVisible();

	await followUpFolder(page).click();
	const item = followUpRow(page, subject);
	await expect(item).toBeVisible();
	await item.click();
	const detail = page.getByRole("region", { name: subject });
	await expect(detail).toContainText("Reminder");

	// Later: a custom time five days on.
	await detail.getByRole("button", { name: "Remind me later" }).click();
	const later = page.getByRole("dialog", { name: "Remind me later" });
	const at = new Date(Date.now() + 5 * 86_400_000);
	at.setHours(9, 15, 0, 0);
	await later.locator("#lm-when-input").fill(localInput(at));
	await later.getByRole("button", { name: "Set reminder" }).click();
	await expect(page.getByText(/^You'll be reminded again /)).toBeVisible();
	await expect(item).toContainText(/09:15\sAM/);

	// Open message goes to the message where it is.
	await detail.getByRole("button", { name: "Open message" }).click();
	await expect(page.getByRole("heading", { level: 1, name: subject })).toBeVisible();

	await followUpFolder(page).click();
	await followUpRow(page, subject).click();
	await page.getByRole("region", { name: subject }).getByRole("button", { name: "Cancel reminder" }).click();
	await expect(followUpRow(page, subject)).toHaveCount(0);
	await openFolder(page, "Inbox");
});

test("the list's menu sets a reminder on the selected message", async ({ page }) => {
	const subject = "Almoço sexta?";
	await findMessage(page, "Inbox", subject);
	await row(page, "Inbox", subject).click({ button: "right" });
	await page.getByRole("menuitem", { name: "Remind me about this" }).click();
	await page.getByRole("dialog", { name: "Remind me about the message" }).locator('[data-preset="tomorrowMorning"]').click();
	await expect(page.getByText(/^You'll be reminded /)).toBeVisible();

	await followUpFolder(page).click();
	await followUpRow(page, subject).click();
	await page.getByRole("region", { name: subject }).getByRole("button", { name: "Cancel reminder" }).click();
	await expect(followUpRow(page, subject)).toHaveCount(0);
});
