/**
 * Sign-in with a provider on the web: `lowmail demo` with LOWMAIL_DEMO_OAUTH=1
 * runs the test server's stub authorization server and offers it on the
 * sign-in page (LOWMAIL_OAUTH=generic). Nothing leaves this machine.
 */
import { expect, test } from "@playwright/test";
import { messageList, rail } from "./helpers";

const button = "Sign in with Demo provider";

test("signs in with the provider and back out", async ({ page, context }) => {
	await page.goto("/");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	await page.getByRole("textbox", { name: "E-mail" }).fill("alice");
	await page.getByRole("link", { name: button }).click();

	// The provider's page, with the address passed on as a hint.
	await expect(page.getByRole("heading", { name: "LowMail test sign-in" })).toBeVisible();
	await expect(page.getByRole("textbox", { name: "E-mail" })).toHaveValue("alice@lowmail.test");
	await page.getByRole("button", { name: "Allow" }).click();

	await expect(messageList(page, "Inbox")).toBeVisible();
	// Back on the app with nothing in the address: no code, no token.
	expect(new URL(page.url()).search).toBe("");
	expect(new URL(page.url()).hash).toBe("");
	const cookies = await context.cookies();
	expect(cookies.map((c) => c.name)).not.toContain("lowmail_oauth");
	const session = cookies.find((c) => c.name === "lowmail_session");
	expect(session?.httpOnly).toBe(true);
	expect(session?.sameSite).toBe("Strict");

	await rail(page).getByRole("button", { name: "Account" }).click();
	await expect(page.getByRole("menu").getByText("alice@lowmail.test")).toBeVisible();
	await page.getByRole("menuitem", { name: "Sign out" }).click();
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
});

test("a sign-in declined at the provider says so", async ({ page }) => {
	await page.goto("/");
	await page.getByRole("link", { name: button }).click();
	await expect(page.getByRole("heading", { name: "LowMail test sign-in" })).toBeVisible();
	await page.getByRole("textbox", { name: "E-mail" }).fill("bob@lowmail.test");
	await page.getByRole("button", { name: "Deny" }).click();

	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	await expect(page.getByText("The sign-in was cancelled at the provider.")).toBeVisible();
	// The error code is read once and taken out of the address.
	await expect.poll(() => new URL(page.url()).hash).toBe("");
	await expect(rail(page)).toHaveCount(0);
});

test("without mail access the sign-in is refused with a clear message", async ({ page }) => {
	await page.goto("/");
	await page.getByRole("link", { name: button }).click();
	await page.getByRole("textbox", { name: "E-mail" }).fill("bob@lowmail.test");
	await page.getByRole("checkbox", { name: "Read and send mail" }).uncheck();
	await page.getByRole("button", { name: "Allow" }).click();

	await expect(page.getByText("LowMail was not allowed to read and send mail. Sign in again and allow mail access.")).toBeVisible();
	await expect(rail(page)).toHaveCount(0);
});

test("password sign-in sits unchanged next to the provider", async ({ page }) => {
	await page.goto("/");
	await expect(page.getByRole("link", { name: button })).toBeVisible();
	await page.getByRole("textbox", { name: "E-mail" }).fill("bob");
	await page.getByRole("textbox", { name: "Password", exact: true }).fill("bob");
	await page.getByRole("button", { name: "Sign in" }).click();
	await expect(messageList(page, "Inbox")).toBeVisible();
});
