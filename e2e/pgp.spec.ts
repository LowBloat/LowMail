import { readFileSync } from "node:fs";
import { expect, test, type Page } from "@playwright/test";
import { alice, bob, findMessage, goTo, messageBody, openMessage, railButton, signIn, typeBody, unique } from "./helpers";

/** The demo key of alice and its passphrase (internal/testserver/pgpdemo). */
const ALICE_KEY = readFileSync(new URL("../internal/testserver/pgpdemo/alice.sec.asc", import.meta.url), "utf8");
const PASSPHRASE = "lowmail-demo";

async function openPgpSettings(page: Page) {
	await goTo(page, "Settings");
	await page.getByRole("navigation", { name: "Settings" }).getByRole("button", { name: "OpenPGP", exact: true }).click();
	await expect(page.getByRole("heading", { name: "OpenPGP", level: 2 })).toBeVisible();
}

async function unlockInDialog(page: Page) {
	const dialog = page.getByRole("dialog", { name: "Unlock OpenPGP key" });
	await expect(dialog).toBeVisible();
	// A wrong passphrase is refused and the dialog stays open.
	await dialog.getByRole("textbox", { name: "Passphrase", exact: true }).fill("not-the-passphrase");
	await dialog.getByRole("button", { name: "Unlock", exact: true }).click();
	await expect(dialog.getByText("Wrong passphrase.")).toBeVisible();
	await dialog.getByRole("textbox", { name: "Passphrase", exact: true }).fill(PASSPHRASE);
	await dialog.getByRole("button", { name: "Unlock", exact: true }).click();
	await expect(dialog).toHaveCount(0);
}

test("an encrypted message opens once the key is unlocked, and a signed one verifies", async ({ page, browser }) => {
	await signIn(page, alice);

	// Import the demo key (its passphrase leaves it unlocked), then lock it.
	await openPgpSettings(page);
	await page.getByRole("button", { name: "Import a private key" }).click();
	await page.getByRole("textbox", { name: "Armored private key" }).fill(ALICE_KEY);
	await page.getByRole("textbox", { name: "Passphrase", exact: true }).fill(PASSPHRASE);
	await page.getByRole("button", { name: "Import", exact: true }).click();
	const keys = page.getByTestId("pgp-keys");
	await expect(keys).toContainText("alice@lowmail.test");
	await expect(keys).toContainText("Unlocked");
	await keys.getByRole("button", { name: "Lock", exact: true }).click();
	await expect(keys).toContainText("Locked");
	await expect(keys).not.toContainText("Unlocked");
	// On a phone the key keeps its room: the buttons go under it.
	const size = page.viewportSize()!;
	await page.setViewportSize({ width: 390, height: 844 });
	expect((await keys.getByText("Alice <alice@lowmail.test>").boundingBox())!.width).toBeGreaterThan(150);
	await page.setViewportSize(size);

	// The encrypted demo message asks for the key, then shows its text.
	const encrypted = "Plano do projeto Aurora (criptografado)";
	await goTo(page, "Mail");
	await findMessage(page, "Inbox", encrypted, "Aurora");
	await openMessage(page, "Inbox", encrypted);
	await expect(page.getByTestId("pgp-locked")).toBeVisible();
	await page.getByTestId("pgp-locked").getByRole("button", { name: "Unlock" }).click();
	await unlockInDialog(page);
	await expect(page.getByTestId("pgp-locked")).toHaveCount(0);
	await expect(messageBody(page, encrypted)).toContainText("projeto Aurora");
	const badge = page.getByTestId("pgp-badge");
	await expect(badge).toContainText("Encrypted");
	await expect(badge).toContainText("(verified)");
	await expect(page.getByRole("region", { name: "Attachments" })).toContainText("orcamento-aurora.csv");
	// In a narrow reader too, all of it can be read.
	await page.setViewportSize({ width: 320, height: 844 });
	expect(await badge.evaluate((b) => [b.scrollWidth - b.clientWidth, b.scrollHeight - b.clientHeight])).toEqual([0, 0]);
	await page.setViewportSize(size);

	// A signed message to bob, who learns alice's key from its Autocrypt header.
	const subject = unique("Mensagem assinada");
	const text = unique("Assinado de verdade");
	await railButton(page, "Compose").click();
	await expect(page.getByRole("region", { name: "New message" })).toBeVisible();
	const to = page.getByRole("combobox", { name: "To" });
	await to.fill(bob.email);
	await to.press("Enter");
	await expect(page.getByRole("button", { name: /^Remove (Bob|bob@lowmail\.test)$/ })).toBeVisible();
	await page.getByRole("textbox", { name: "Subject" }).fill(subject);
	await typeBody(page, text);
	await page.getByRole("switch", { name: "Sign" }).check();
	await page.getByRole("button", { name: "Send", exact: true }).click();
	await expect(page.getByText("Message sent.")).toBeVisible({ timeout: 30_000 });

	const context = await browser.newContext();
	try {
		const bobPage = await context.newPage();
		await signIn(bobPage, bob);
		await openMessage(bobPage, "Inbox", subject);
		await expect(messageBody(bobPage, subject)).toContainText(text);
		await expect(bobPage.getByTestId("pgp-badge")).toContainText("Signed by Alice");
		await expect(bobPage.getByTestId("pgp-badge")).toContainText("(verified)");
	} finally {
		await context.close();
	}
});
