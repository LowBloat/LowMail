import { expect, test, type Page } from "@playwright/test";
import { alice, folder, messageBody, messageList, moreAction, openFolder, openMessage, railButton, row, signIn } from "./helpers";

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

/** Picks a quick filter of the list's sort menu (the menu stays open after a pick). */
async function showOnly(page: Page, option: "All" | "Unread") {
	await page.getByRole("button", { name: "Sort" }).click();
	const choice = page.getByRole("menuitemradio", { name: option, exact: true });
	await choice.click();
	await expect(choice).toHaveAttribute("aria-checked", "true");
	await page.keyboard.press("Escape");
	await expect(page.getByRole("menu")).toHaveCount(0);
}

test("the inbox lists the seeded messages and folders", async ({ page }) => {
	const inbox = messageList(page, "Inbox");
	for (const subject of ["Testando o LowMail", "Reunião de planejamento – Q4", "[lowmail/core] Pull request #42 merged", "Almoço sexta?"]) {
		await expect(inbox.getByRole("option", { name: subject })).toBeVisible();
	}
	for (const name of ["Inbox", "Drafts", "Sent", "Trash", "Projetos"]) {
		await expect(folder(page, name)).toBeVisible();
	}
	// The unread counter of the inbox is shown on the rail.
	await expect(railButton(page, "Mail")).toContainText(/\d+/);
});

test("opens a message and shows its body", async ({ page }) => {
	const subject = "Reunião de planejamento – Q4";
	await openMessage(page, "Inbox", subject);
	await expect(page.getByText("<mariana.costa@acme.com.br>")).toBeVisible();
	await expect(messageBody(page, subject)).toContainText("Podemos marcar a reunião de planejamento do Q4");
	await expect(page.getByRole("button", { name: "Reply", exact: true })).toBeVisible();
});

test("searches the folder and clears the search", async ({ page }) => {
	const inbox = messageList(page, "Inbox");
	const search = page.getByRole("searchbox", { name: "Search mail" });
	await search.fill("Atlas");
	await search.press("Enter");
	await expect(inbox.getByRole("option", { name: "Kickoff do projeto Atlas" })).toBeVisible();
	await expect(inbox.getByRole("option", { name: "Testando o LowMail" })).toHaveCount(0);

	await search.fill("no message talks about this zxqv");
	await search.press("Enter");
	await expect(page.getByText("Nothing found")).toBeVisible();

	await page.getByRole("button", { name: "Clear search" }).click();
	await expect(inbox.getByRole("option", { name: "Testando o LowMail" })).toBeVisible();
	await expect(search).toHaveValue("");
});

test("flags, unflags and marks a message as unread", async ({ page }) => {
	const subject = "Almoço sexta?";
	const item = row(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);

	await moreAction(page, "Flag");
	await expect(item.getByRole("button", { name: "Remove flag" })).toBeVisible();
	await moreAction(page, "Remove flag");
	await expect(item.getByRole("button", { name: "Flag", exact: true })).toBeAttached();
	await expect(item.getByRole("button", { name: "Remove flag" })).toHaveCount(0);

	await moreAction(page, "Mark as unread");
	await page.getByRole("button", { name: "More actions" }).click();
	await expect(page.getByRole("menuitem", { name: "Mark as read", exact: true })).toBeVisible();
	await page.keyboard.press("Escape");

	// The server agrees: the message is among the unread ones.
	await showOnly(page, "Unread");
	await expect(item).toBeVisible();
	await expect(row(page, "Inbox", "Seu extrato de outubro está disponível")).toHaveCount(0);
	await showOnly(page, "All");
	await expect(row(page, "Inbox", "Testando o LowMail")).toBeVisible();
});

test("moves a message to another folder", async ({ page }) => {
	const subject = "LOW-128: Sync de pastas IMAP";
	await openMessage(page, "Inbox", subject);
	await moreAction(page, "Move to…");
	const dialog = page.getByRole("dialog", { name: "Move 1 message" });
	await dialog.getByRole("button", { name: "Projetos", exact: true }).click();
	await expect(page.getByText("Message moved to Projetos.")).toBeVisible();
	await expect(row(page, "Inbox", subject)).toHaveCount(0);

	await openFolder(page, "Projetos");
	await expect(row(page, "Projetos", subject)).toBeVisible();
});
