import { expect, test, type Browser, type Page } from "@playwright/test";
import { alice, bob, findMessage, labelled, messageBody, openFolder, openMessage, railButton, row, signIn, typeBody, unique } from "./helpers";

/** Signs bob in on a browser context of his own and hands over his page. */
async function asBob(browser: Browser, check: (page: Page) => Promise<void>) {
	const context = await browser.newContext();
	try {
		const page = await context.newPage();
		await signIn(page, bob);
		await check(page);
	} finally {
		await context.close();
	}
}

test("a reply is kept in Sent and reaches the sender", async ({ page, browser }) => {
	const original = "Testando o LowMail";
	const replySubject = unique(`Re: ${original}`);
	const text = unique("Recebido, Bob! Resposta de teste");

	await signIn(page, alice);
	await findMessage(page, "Inbox", original);
	await openMessage(page, "Inbox", original);
	await page.getByRole("button", { name: "Reply", exact: true }).click();

	// The recipient and subject come from the original message.
	await expect(page.getByRole("button", { name: "Remove Bob" })).toBeVisible();
	const subjectField = page.getByRole("textbox", { name: "Subject" });
	await expect(subjectField).toHaveValue(`Re: ${original}`);
	// A subject of its own, so replies of earlier runs or repeats don't match.
	await subjectField.fill(replySubject);
	await typeBody(page, text);
	await page.getByRole("button", { name: "Send", exact: true }).click();
	// Undo send holds the message for 10 s by default before it goes out.
	await expect(page.getByText("Message sent.")).toBeVisible({ timeout: 30_000 });

	await openFolder(page, "Sent");
	await expect(row(page, "Sent", replySubject)).toBeVisible();

	await asBob(browser, async (bobPage) => {
		await openMessage(bobPage, "Inbox", replySubject);
		await expect(bobPage.getByText("<alice@lowmail.test>")).toBeVisible();
		await expect(messageBody(bobPage, replySubject)).toContainText(text);
	});
});

test("a new message with an attachment is sent and received", async ({ page, browser }) => {
	const subject = unique("Planilha de teste");
	const filename = "relatorio-e2e.txt";

	await signIn(page, alice);
	await railButton(page, "Compose").click();
	await expect(page.getByRole("region", { name: "New message" })).toBeVisible();

	const to = page.getByRole("combobox", { name: "To" });
	await to.fill(bob.email);
	await to.press("Enter");
	await expect(page.getByRole("button", { name: `Remove ${bob.email}` })).toBeVisible();
	await page.getByRole("textbox", { name: "Subject" }).fill(subject);
	await typeBody(page, "Segue o arquivo com os números da semana.");

	const chooser = page.waitForEvent("filechooser");
	await labelled(page, "Attach files").click();
	await (await chooser).setFiles({ name: filename, mimeType: "text/plain", buffer: Buffer.from("semana;total\n1;42\n") });
	// The remove button appears once the upload is done.
	await expect(page.getByRole("button", { name: `Remove ${filename}` })).toBeVisible();

	await page.getByRole("button", { name: "Send", exact: true }).click();
	// Undo send holds the message for 10 s by default before it goes out.
	await expect(page.getByText("Message sent.")).toBeVisible({ timeout: 30_000 });
	await expect(page.getByRole("region", { name: "New message" })).toHaveCount(0);

	await openFolder(page, "Sent");
	await openMessage(page, "Sent", subject);
	await expect(page.getByRole("region", { name: "Attachments" })).toContainText(filename);

	await asBob(browser, async (bobPage) => {
		await openMessage(bobPage, "Inbox", subject);
		await expect(messageBody(bobPage, subject)).toContainText("Segue o arquivo com os números da semana.");
		await expect(bobPage.getByRole("region", { name: "Attachments" })).toContainText(filename);
	});
});

test("an address still in the field is a recipient, and a wrong one holds the message", async ({ page }) => {
	await signIn(page, alice);
	await railButton(page, "Compose").click();
	const to = page.getByRole("combobox", { name: "To" });
	await to.fill(bob.email);
	await to.press("Enter");
	await page.getByRole("textbox", { name: "Subject" }).fill(unique("Dois destinatários"));

	// As a tap does: the click comes before the field has reacted to losing the focus.
	const send = page.getByRole("button", { name: "Send", exact: true });
	await to.fill("carol@example");
	await send.dispatchEvent("click");
	await expect(page.getByRole("region", { name: "Notifications" }).getByText("Invalid address: carol@example")).toBeVisible();
	await expect(page.getByRole("region", { name: "New message" })).toBeVisible();

	await to.fill(alice.email);
	const sent = page.waitForRequest((r) => r.url().endsWith("/api/rpc/messages.sendLater"));
	await send.dispatchEvent("click");
	const { draft } = (await sent).postDataJSON() as { draft: { to: { email: string }[] } };
	expect(draft.to.map((a) => a.email)).toEqual([bob.email, alice.email]);
	await page.getByRole("button", { name: "Undo" }).click();
	await expect(page.getByRole("region", { name: "New message" })).toBeVisible();
});

test("suggestions that come after the address was entered add nobody", async ({ page }) => {
	// A contact whose address ends like the one typed.
	await page.route("**/api/rpc/compose.suggest", async (route) => {
		await page.waitForTimeout(300);
		await route.fulfill({ json: [{ name: null, email: "mariana@example.com" }] });
	});
	await signIn(page, alice);
	await railButton(page, "Compose").click();
	const to = page.getByRole("combobox", { name: "To" });
	const asked = page.waitForRequest("**/api/rpc/compose.suggest");
	const answered = page.waitForResponse("**/api/rpc/compose.suggest");
	await to.pressSequentially("ana@example.com");
	await asked;
	await to.press("Enter");
	await answered;
	await to.press("Tab");
	await expect(page.getByRole("button", { name: /^Remove / })).toHaveCount(1);
});
