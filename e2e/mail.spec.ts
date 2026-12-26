import { expect, test, type Page } from "@playwright/test";
import { alice, bob, findMessage, folder, messageBody, messageList, moreAction, openFolder, openMessage, railButton, row, signIn, unique } from "./helpers";
import { deliver, plainMail } from "./smtp";

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

/** Picks a quick filter of the list's sort menu (a server search; the menu stays open after a pick). */
async function showOnly(page: Page, option: "All" | "Unread" | "Flagged") {
	await page.getByRole("button", { name: "Sort" }).click();
	const choice = page.getByRole("menuitemradio", { name: option, exact: true });
	await choice.click();
	await expect(choice).toHaveAttribute("aria-checked", "true");
	await page.keyboard.press("Escape");
	await expect(page.getByRole("menu")).toHaveCount(0);
}

/** Waits for the server to answer a flag change (the list shows it before that). */
function flagsStored(page: Page) {
	return page.waitForResponse((r) => r.url().endsWith("/api/rpc/messages.flags") && r.ok());
}

test("the inbox lists the seeded messages and folders", async ({ page }) => {
	const inbox = messageList(page, "Inbox");
	await expect(inbox.getByRole("option").first()).toBeVisible();
	for (const name of ["Inbox", "Drafts", "Sent", "Trash", "Projetos"]) {
		await expect(folder(page, name)).toBeVisible();
	}
	// The unread counter of the inbox is shown on the rail.
	await expect(railButton(page, "Mail")).toContainText(/\d+/);
	// Only the rows in view are rendered: look the seeded messages up.
	for (const subject of ["Testando o LowMail", "Reunião de planejamento – Q4", "[lowmail/core] Pull request #42 merged", "Almoço sexta?"]) {
		await findMessage(page, "Inbox", subject);
	}
});

test("opens a message and shows its body", async ({ page }) => {
	const subject = "Reunião de planejamento – Q4";
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);
	await expect(page.getByText("<mariana.costa@acme.com.br>")).toBeVisible();
	await expect(messageBody(page, subject)).toContainText("Podemos marcar a reunião de planejamento do Q4");
	await expect(page.getByRole("button", { name: "Reply", exact: true })).toBeVisible();
});

test("searches the folder and clears the search", async ({ page }) => {
	const inbox = messageList(page, "Inbox");
	const search = page.getByRole("combobox", { name: "Search mail" });
	await findMessage(page, "Inbox", "Kickoff do projeto Atlas", "Atlas");
	await expect(inbox.getByRole("option", { name: "Testando o LowMail" })).toHaveCount(0);

	await search.fill("no message talks about this zxqv");
	await search.press("Enter");
	await expect(page.getByText("Nothing found")).toBeVisible();

	await page.getByRole("button", { name: "Clear search" }).click();
	await expect(search).toHaveValue("");
	await expect(page.getByText("Nothing found")).toHaveCount(0);
	await expect(inbox.getByRole("option").first()).toBeVisible();
});

test("flags, unflags and marks a message as unread", async ({ page }) => {
	const subject = "Almoço sexta?";
	const item = row(page, "Inbox", subject);
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);

	let stored = flagsStored(page);
	await moreAction(page, "Flag");
	await expect(item.getByRole("button", { name: "Remove flag" })).toBeVisible();
	await stored;
	// The server agrees: the message is among the flagged ones.
	await showOnly(page, "Flagged");
	await expect(item).toBeVisible();
	await expect(item.getByRole("button", { name: "Remove flag" })).toBeVisible();

	stored = flagsStored(page);
	await item.getByRole("button", { name: "Remove flag" }).click();
	await expect(item.getByRole("button", { name: "Flag", exact: true })).toBeAttached();
	await stored;
	// Searched again: no longer flagged on the server.
	await showOnly(page, "All");
	await showOnly(page, "Flagged");
	await expect(page.getByText("Nothing found")).toBeVisible();
	await expect(item).toHaveCount(0);

	await showOnly(page, "All");
	await openMessage(page, "Inbox", subject);
	stored = flagsStored(page);
	await moreAction(page, "Mark as unread");
	await stored;
	await page.getByRole("button", { name: "More actions" }).click();
	await expect(page.getByRole("menuitem", { name: "Mark as read", exact: true })).toBeVisible();
	await page.keyboard.press("Escape");

	// The server agrees: the message is among the unread ones.
	await showOnly(page, "Unread");
	await expect(item).toBeVisible();
});

test("moves a message to another folder", async ({ page }) => {
	const subject = "LOW-128: Sync de pastas IMAP";
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);
	await moreAction(page, "Move to…");
	const dialog = page.getByRole("dialog", { name: "Move 1 message" });
	await dialog.getByRole("button", { name: "Projetos", exact: true }).click();
	await expect(page.getByText("Message moved to Projetos.")).toBeVisible();
	await expect(row(page, "Inbox", subject)).toHaveCount(0);

	await openFolder(page, "Projetos");
	await findMessage(page, "Projetos", subject);
	// Searched again in the inbox: it is gone from the server's inbox too.
	await openFolder(page, "Inbox");
	await page.getByRole("combobox", { name: "Search mail" }).fill(subject);
	await page.getByRole("combobox", { name: "Search mail" }).press("Enter");
	await expect(page.getByText("Nothing found")).toBeVisible();
});

test("a message as tall as its frame does not grow without an end", async ({ page }) => {
	const subject = unique("Altura");
	const html = "<html><head><style>html,body{height:100%}body{padding:20px}</style></head><body><p>Promo</p></body></html>";
	await deliver(bob, bob.email, alice.email, plainMail(`Bob <${bob.email}>`, alice.email, subject, html).replace("text/plain", "text/html"));
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);
	await expect(messageBody(page, subject)).toContainText("Promo");
	await page.waitForTimeout(500);
	expect((await page.locator(`iframe[title="${subject}"]`).boundingBox())!.height).toBeLessThan(200);
});

test("ticking messages selects them and opens none", async ({ page }) => {
	const rows = messageList(page, "Inbox").getByRole("option");
	const box = (n: number) => rows.nth(n).getByRole("checkbox", { name: "Select" });
	await box(1).click();
	await box(2).click();
	await expect(page.getByText("2 selected", { exact: true })).toBeVisible();
	await expect(page.getByText("2 messages selected")).toBeVisible();
	// With Shift, all from the last one ticked.
	await box(5).click({ modifiers: ["Shift"] });
	await expect(page.getByText("5 selected", { exact: true })).toBeVisible();
	await box(1).click();
	await expect(page.getByText("4 selected", { exact: true })).toBeVisible();
	await expect(box(1)).not.toBeChecked();
	await expect(page.getByText("4 messages selected")).toBeVisible();
	await page.getByRole("button", { name: "Clear selection" }).click();
});

test("Enter presses the button with the focus, and opens the message after moving in the list", async ({ page }) => {
	await messageList(page, "Inbox").getByRole("option").nth(1).click();
	await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
	const create = page.getByRole("button", { name: "New folder" });
	await create.focus();
	await page.keyboard.press("Enter");
	await expect(page.getByRole("dialog", { name: "New folder" })).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(create).toBeFocused();
	await page.keyboard.press("j");
	await page.keyboard.press("Enter");
	await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
	await expect(page.getByRole("dialog")).toHaveCount(0);
});

test("a folder's menu gives the focus back to the folder", async ({ page }) => {
	const errors: Error[] = [];
	page.on("pageerror", (e) => errors.push(e));
	const target = folder(page, "Projetos");
	await target.focus();
	await target.click({ button: "right" });
	await expect(page.getByRole("menuitem", { name: "Rename folder" })).toBeVisible();
	await page.keyboard.press("Escape");
	await expect(page.getByRole("menu")).toHaveCount(0);
	await expect(target).toBeFocused();
	expect(errors).toEqual([]);
});

test("the search filters scroll in a window too low for them", async ({ page }) => {
	// 1440x900 at 200 % zoom.
	await page.setViewportSize({ width: 720, height: 450 });
	await page.getByRole("button", { name: "Search filters" }).click();
	const submit = page.getByRole("button", { name: "Search", exact: true });
	await submit.scrollIntoViewIfNeeded();
	await expect(submit).toBeInViewport({ ratio: 1 });
});

test.describe("on a phone", () => {
	test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

	test("a message that could not be opened leaves a way back to the list", async ({ page }) => {
		await page.route("**/api/rpc/messages.get", (r) => r.abort());
		await messageList(page, "Inbox").getByRole("option").nth(3).click();
		await expect(page.getByText("The message could not be opened")).toBeVisible();
		await page.getByRole("button", { name: "Back" }).click();
		await expect(messageList(page, "Inbox")).toBeVisible();
	});

	test("a menu shows its last choices when the screen has room for them", async ({ page }) => {
		await page.getByRole("button", { name: "Sort" }).click();
		await expect(page.getByRole("menuitemradio", { name: "Unanswered", exact: true })).toBeInViewport({ ratio: 1 });
	});
});
