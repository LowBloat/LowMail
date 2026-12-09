import { expect, test, type Page } from "@playwright/test";
import { alice, findMessage, openFolder, openMessage, signIn } from "./helpers";

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

/** Opens a seeded invitation of the inbox and returns its card. */
async function openInvite(page: Page, subject: string) {
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);
	const card = page.getByRole("region", { name: "Calendar invitation" });
	await expect(card).toBeVisible();
	return card;
}

test("answers an invitation with a note and remembers the answer", async ({ page }) => {
	const card = await openInvite(page, "Convite: Revisão do roadmap Q1");
	await expect(card.getByRole("heading", { name: "Revisão do roadmap Q1" })).toBeVisible();
	await expect(card).toContainText("Organized by Mariana Costa");
	await expect(card).toContainText("Sala Atlas, 3º andar");
	// 14:00 in São Paulo, the browser's zone too: no second time.
	await expect(card).toContainText("2:00");
	await expect(card).not.toContainText("for the organizer");
	await expect(card).toContainText("Pedro Almeida (optional)");
	await expect(card).toContainText("Maybe");

	await card.getByRole("button", { name: "Add a note" }).click();
	await card.getByRole("textbox", { name: "Note to the organizer" }).fill("Levo os números do trimestre.");
	const sent = page.waitForResponse((r) => r.url().endsWith("/api/rpc/calendar.respond") && r.ok());
	await card.getByRole("button", { name: "Yes", exact: true }).click();
	await sent;
	await expect(page.getByText("Answer sent to Mariana Costa.")).toBeVisible();
	await expect(card.getByTestId("invite-answer")).toContainText("Accepted");

	// Opened again, the card still knows the answer.
	await page.reload();
	await expect(page.getByRole("listbox", { name: "Inbox", exact: true })).toBeVisible();
	const again = await openInvite(page, "Convite: Revisão do roadmap Q1");
	await expect(again.getByTestId("invite-answer")).toContainText("Accepted");

	// The answer is kept in Sent, with the subject in the interface's language.
	await openFolder(page, "Sent");
	await findMessage(page, "Sent", "Accepted: Revisão do roadmap Q1");
});

test("shows the organizer's zone, recurrences, cancellations and answers", async ({ page }) => {
	const sync = await openInvite(page, "Invitation: Partner sync");
	await expect(sync).toContainText("America/New York");
	await expect(sync).toContainText("for the organizer");
	await expect(sync.getByRole("button", { name: "Yes", exact: true })).toBeVisible();

	const daily = await openInvite(page, "Convite: Daily do time");
	await expect(daily).toContainText("Weekly, on Monday, Wednesday, and Friday, 24 times");

	const cancelled = await openInvite(page, "Cancelado: Almoço com fornecedores");
	await expect(cancelled).toContainText("Cancelled");
	await expect(cancelled.getByRole("button", { name: "Yes", exact: true })).toHaveCount(0);

	const reply = await openInvite(page, "Accepted: Partnership kickoff");
	await expect(reply).toContainText("Sarah Johnson accepted");

	const download = page.waitForEvent("download");
	await reply.getByRole("button", { name: "Download .ics" }).click();
	expect((await download).suggestedFilename()).toMatch(/\.ics$/);
});
