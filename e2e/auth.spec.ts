import { expect, test } from "@playwright/test";
import { alice, messageList, rail, signIn, submitSignIn } from "./helpers";

test("a wrong password is refused with a message", async ({ page }) => {
	await submitSignIn(page, { email: alice.email, password: "not-the-password" });
	await expect(page.getByText("Wrong user name or password.")).toBeVisible();
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	await expect(rail(page)).toHaveCount(0);
});

test("empty fields are caught before reaching the server", async ({ page }) => {
	await page.goto("/");
	await page.getByRole("button", { name: "Sign in" }).click();
	await expect(page.getByText("Enter your e-mail and password.")).toBeVisible();
});

test("signs in, keeps the session on reload and signs out", async ({ page }) => {
	await signIn(page, alice);
	await expect(rail(page)).toBeVisible();

	await page.reload();
	await expect(messageList(page, "Inbox")).toBeVisible();

	await rail(page).getByRole("button", { name: "Account" }).click();
	await expect(page.getByRole("menu").getByText(alice.email)).toBeVisible();
	await page.getByRole("menuitem", { name: "Sign out" }).click();
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();

	// The session is gone on the server too.
	await page.reload();
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	await expect(rail(page)).toHaveCount(0);
});
