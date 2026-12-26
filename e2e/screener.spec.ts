import { expect, test, type Page } from "@playwright/test";
import { alice, bob, findMessage, folder, goTo, messageList, openFolder, signIn, unique } from "./helpers";
import { deliver, plainMail } from "./smtp";

async function readingSettings(page: Page) {
	await goTo(page, "Settings");
	await page.getByRole("navigation", { name: "Settings" }).getByRole("button", { name: "Reading", exact: true }).click();
	await expect(page.getByRole("heading", { level: 2, name: "Reading" })).toBeVisible();
}

function screenerSwitch(page: Page) {
	return page.getByRole("switch", { name: "Screen first-time senders" });
}

/** A sender group of the Screener. */
function group(page: Page, email: string) {
	return page.getByTestId("screener").locator(`[data-sender="${email}"]`);
}

test("screens first-time senders, allows and blocks them", async ({ page }) => {
	const tag = Date.now().toString(36);
	const friend = `nova.${tag}@example.org`;
	const spammer = `ofertas.${tag}@spam.example`;
	const hello = unique("Oi, sou nova por aqui");
	const promo = unique("Ganhe agora");
	const again = unique("Mais uma oferta");

	await signIn(page, alice);
	await readingSettings(page);
	await expect(screenerSwitch(page)).toBeEnabled();
	await expect(screenerSwitch(page)).not.toBeChecked();
	await screenerSwitch(page).click();
	await expect(page.getByText("New senders will be screened.")).toBeVisible();
	await expect(screenerSwitch(page)).toBeChecked();

	try {
		await goTo(page, "Mail");
		await deliver(bob, friend, alice.email, plainMail(`Nova Pessoa <${friend}>`, alice.email, hello, "Oi Alice!"));
		await deliver(bob, spammer, alice.email, plainMail(`Ofertas <${spammer}>`, alice.email, promo, "Compre!"));

		// The folder pane points to the senders waiting.
		const banner = page.getByTestId("screener-banner");
		await expect(banner).toContainText("from new senders");
		await banner.click();
		await expect(group(page, friend)).toContainText(hello);
		await expect(group(page, spammer)).toContainText(promo);

		// Allow, undo, allow again.
		await group(page, friend).getByRole("button", { name: "Allow" }).click();
		await expect(page.getByText("Nova Pessoa allowed: their mail is in the inbox.")).toBeVisible();
		await expect(group(page, friend)).toHaveCount(0);
		await page.getByRole("button", { name: "Undo" }).click();
		await expect(group(page, friend)).toContainText(hello);
		await group(page, friend).getByRole("button", { name: "Allow" }).click();
		await expect(group(page, friend)).toHaveCount(0);

		// Block: to spam, and later mail too.
		await group(page, spammer).getByRole("button", { name: "Block" }).click();
		await expect(page.getByText("Ofertas blocked: their mail goes to spam.")).toBeVisible();
		await expect(group(page, spammer)).toHaveCount(0);
		await deliver(bob, spammer, alice.email, plainMail(`Ofertas <${spammer}>`, alice.email, again, "Compre mais!"));

		await openFolder(page, "Inbox");
		await findMessage(page, "Inbox", hello);
		await openFolder(page, "Spam");
		await findMessage(page, "Spam", promo);
		await findMessage(page, "Spam", again);

		// The lists can be edited in the settings.
		await readingSettings(page);
		await expect(page.getByText(friend)).toBeVisible();
		await page.getByRole("button", { name: `Unblock ${spammer}` }).click();
		await expect(page.getByRole("button", { name: `Unblock ${spammer}` })).toHaveCount(0);
		await page.getByRole("button", { name: `Remove ${friend} from the allowed senders` }).click();
		await expect(page.getByText(friend)).toHaveCount(0);
	} finally {
		// Other runs against the same data start without screening.
		await readingSettings(page);
		if (await screenerSwitch(page).isChecked()) {
			await screenerSwitch(page).click();
			await expect(screenerSwitch(page)).not.toBeChecked();
		}
	}
});

test("every session counts the senders waiting", async ({ page, browser }) => {
	const tag = Date.now().toString(36);
	const other = await (await browser.newContext()).newPage();
	await signIn(page, alice);
	await signIn(other, alice);
	await readingSettings(page);
	await screenerSwitch(page).click();
	await expect(page.getByText("New senders will be screened.")).toBeVisible();

	try {
		await goTo(page, "Mail");
		await other.reload();
		await expect(messageList(other, "Inbox")).toBeVisible();
		// The first answer about the folder comes last: it is old by then.
		let asked = 0;
		await page.route("**/api/rpc/folders.counts", async (route) => {
			const first = !!route.request().postData()?.includes('"Screener"') && ++asked === 1;
			const response = await route.fetch();
			if (first) await new Promise((resolve) => setTimeout(resolve, 2000));
			await route.fulfill({ response });
		});
		for (const name of ["um", "dois", "tres"]) {
			const from = `${name}.${tag}@example.org`;
			await deliver(bob, from, alice.email, plainMail(`${name} <${from}>`, alice.email, unique("Oi"), "Oi!"));
		}
		// Either session may move a message; both show all of them, and still do after the late answer.
		const three = "3 messages from new senders";
		await expect(page.getByTestId("screener-banner")).toContainText(three);
		await expect(other.getByTestId("screener-banner")).toContainText(three);
		expect(asked).toBeGreaterThan(1);
		await page.waitForTimeout(2500);
		await expect(page.getByTestId("screener-banner")).toContainText(three);
	} finally {
		await page.unrouteAll({ behavior: "ignoreErrors" });
		await folder(page, "Screener").click();
		const blocks = page.getByTestId("screener").getByRole("button", { name: "Block" });
		while (await blocks.count()) {
			const left = await blocks.count();
			await blocks.first().click();
			await expect(blocks).toHaveCount(left - 1);
		}
		await readingSettings(page);
		for (const name of ["um", "dois", "tres"]) await page.getByRole("button", { name: `Unblock ${name}.${tag}@example.org` }).click();
		await screenerSwitch(page).click();
		await expect(screenerSwitch(page)).not.toBeChecked();
		await other.context().close();
	}
});
