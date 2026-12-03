import { expect, test, type Page } from "@playwright/test";
import { alice, goTo, messageList, signIn } from "./helpers";

/** The seeded conversation: four messages in the inbox, Alice's reply in Sent. */
const SUBJECT = "Migração do servidor de e-mail";

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

// Grouping is a saved preference: the other tests expect it off.
test.afterEach(async ({ page }) => {
	await page.keyboard.press("Escape");
	await goTo(page, "Mail");
	// A selection hides the list's title bar (and the toggle in it).
	const clear = page.getByRole("button", { name: "Clear selection" });
	if (await clear.isVisible()) await clear.click();
	await setGrouping(page, false);
});

function groupToggle(page: Page) {
	return page.getByRole("button", { name: "Group by conversation", exact: true });
}

async function setGrouping(page: Page, on: boolean) {
	const toggle = groupToggle(page);
	if ((await toggle.getAttribute("aria-pressed")) !== String(on)) {
		const saved = page.waitForResponse((r) => r.url().endsWith("/api/rpc/settings.set") && r.ok());
		await toggle.click();
		await saved;
	}
	await expect(toggle).toHaveAttribute("aria-pressed", String(on));
}

async function search(page: Page, text: string) {
	const box = page.getByRole("combobox", { name: "Search mail" });
	await box.fill(text);
	await box.press("Enter");
}

test("groups a conversation into one row that expands and opens", async ({ page }) => {
	const inbox = messageList(page, "Inbox");
	await setGrouping(page, true);
	await search(page, "Migração");
	const rows = inbox.getByRole("option");
	await expect(rows).toHaveCount(1);
	const conversation = rows.first();
	await expect(conversation).toContainText(SUBJECT);
	await expect(conversation).toContainText("Carlos, Mariana");
	await expect(conversation.getByTitle("4 messages")).toBeVisible();

	// Inline: the other messages under the row, and back.
	await conversation.getByRole("button", { name: "Show the conversation's messages" }).click();
	await expect(rows).toHaveCount(4);
	await conversation.getByRole("button", { name: "Hide the conversation's messages" }).click();
	await expect(rows).toHaveCount(1);

	// Opening it shows its unread message and the whole conversation, Alice's reply from Sent included.
	await conversation.click();
	await expect(page.getByRole("heading", { level: 1, name: `Re: ${SUBJECT}` })).toBeVisible();
	const thread = page.getByRole("region", { name: "Conversation" });
	await expect(thread).toContainText("5 messages in this conversation");
	await expect(thread.getByText("me", { exact: true })).toBeVisible();

	// Arrow keys expand and collapse the conversation under the cursor.
	await page.keyboard.press("ArrowRight");
	await expect(rows).toHaveCount(4);
	await page.keyboard.press("ArrowLeft");
	await expect(rows).toHaveCount(1);
});

test("actions on a conversation apply to all its messages", async ({ page }) => {
	const inbox = messageList(page, "Inbox");
	await setGrouping(page, true);
	await search(page, "Migração");
	const rows = inbox.getByRole("option");
	await expect(rows).toHaveCount(1);
	await expect(rows.first().getByTitle("4 messages")).toBeVisible();
	await rows.first().getByRole("checkbox", { name: "Select" }).check();
	await expect(page.getByText("1 selected")).toBeVisible();

	// With an unread message the toggle reads them all, then unreads them all.
	const someUnread = (await rows.first().getAttribute("class"))?.includes("lm-row--unread");
	for (const unread of someUnread ? [false, true] : [true]) {
		const stored = page.waitForResponse((r) => r.url().endsWith("/api/rpc/messages.flags") && r.ok());
		await page.getByLabel("Mark as read/unread", { exact: true }).click();
		await stored;
		if (unread) await expect(rows.first()).toHaveClass(/lm-row--unread/);
		else await expect(rows.first()).not.toHaveClass(/lm-row--unread/);
	}
	await page.getByRole("button", { name: "Clear selection" }).click();

	// Every message of it is unread on the server: listed one by one again.
	await setGrouping(page, false);
	await expect(rows).toHaveCount(4);
	for (let i = 0; i < 4; i++) await expect(rows.nth(i)).toHaveClass(/lm-row--unread/);
});

test("a search in every folder is grouped too, and the setting lives in Reading", async ({ page }) => {
	await goTo(page, "Settings");
	await page.getByRole("navigation", { name: "Settings" }).getByRole("button", { name: "Reading", exact: true }).click();
	const saved = page.waitForResponse((r) => r.url().endsWith("/api/rpc/settings.set") && r.ok());
	await page.getByRole("switch", { name: "Group by conversation" }).click();
	await saved;
	await goTo(page, "Mail");
	await expect(groupToggle(page)).toHaveAttribute("aria-pressed", "true");

	await search(page, "in:all Migração");
	const results = messageList(page, "Results in every folder").getByRole("option");
	await expect(results).toHaveCount(1);
	await expect(results.first().getByTitle("5 messages")).toBeVisible();
	await expect(results.first()).toContainText(/\bme\b/);
});
