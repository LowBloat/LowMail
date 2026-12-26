import { expect, test, type Page } from "@playwright/test";
import { alice, goTo, labelled, signIn, unique } from "./helpers";

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

async function settingsSection(page: Page, name: string) {
	await goTo(page, "Settings");
	await page.getByRole("navigation", { name: "Settings" }).getByRole("button", { name, exact: true }).click();
	await expect(page.getByRole("heading", { level: 2, name })).toBeVisible();
}

/**
 * An option of a segmented control, found by its text. The setting's row is
 * a <label> around the whole control, so the control's first option takes
 * the row's text as its accessible name and a name match would miss it.
 */
function segment(page: Page, text: string) {
	return page.getByRole("radio").filter({ hasText: new RegExp(`^\\s*${text}\\s*$`) });
}

function settingSaved(page: Page) {
	return page.waitForResponse((r) => r.url().endsWith("/api/rpc/settings.set") && r.ok());
}

test("the choices of a setting carry its name", async ({ page }) => {
	await settingsSection(page, "General");
	await expect(page.getByRole("button", { name: /^Language/ })).toBeVisible();
	for (const name of ["Theme", "Reading pane", "Density"]) await expect(page.getByRole("group", { name, exact: true })).toBeVisible();
	await settingsSection(page, "Reading");
	await expect(page.getByRole("button", { name: /^Remote images/ })).toBeVisible();
});

test("the keyboard's place shows on a switch that is on", async ({ page }) => {
	await settingsSection(page, "Composing");
	const on = page.getByRole("switch", { checked: true }).first();
	await on.focus();
	await page.keyboard.press("Shift+Tab");
	await page.keyboard.press("Tab");
	await expect(on).toBeFocused();
	// The ring has the colour of the switch: it is seen only when it is around it.
	const track = page.locator("[data-ca-ring]:has(:focus)");
	await expect(track).toHaveCSS("outline-style", "solid");
	await expect(track).toHaveCSS("outline-offset", "2px");
});

test("the actions of a folder are on its row", async ({ page }) => {
	await settingsSection(page, "Folders");
	const cells = page.getByRole("row", { name: /Projetos/ }).getByRole("cell");
	await expect(cells).toHaveCount(4);
	const ends = await cells.evaluateAll((all) => all.map((c) => Math.round(c.getBoundingClientRect().bottom)));
	expect(new Set(ends).size).toBe(1);
});

test("a preference is saved on the server and survives a reload", async ({ page }) => {
	await settingsSection(page, "General");
	await expect(segment(page, "Compact")).toHaveAttribute("aria-checked", "true");

	const saved = settingSaved(page);
	await segment(page, "Comfortable").click();
	await saved;
	await expect(segment(page, "Comfortable")).toHaveAttribute("aria-checked", "true");

	await page.reload();
	await settingsSection(page, "General");
	await expect(segment(page, "Comfortable")).toHaveAttribute("aria-checked", "true");
	await expect(segment(page, "Compact")).toHaveAttribute("aria-checked", "false");

	// Back to the default, so other runs against the same data start equal.
	const restored = settingSaved(page);
	await segment(page, "Compact").click();
	await restored;
});

test("creates a contact", async ({ page }) => {
	const name = unique("Joana Teste");
	const email = `joana.${Date.now()}@example.com`;

	await goTo(page, "Contacts");
	// The toolbar's button (the empty state has one too, without a label of its own).
	await labelled(page, "New contact").click();
	await page.getByRole("textbox", { name: "Name" }).fill(name);
	await page.getByRole("textbox", { name: "E-mail" }).fill(email);
	await page.getByRole("textbox", { name: "Company" }).fill("Acme");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect(page.getByText("Contact saved.")).toBeVisible();

	const item = page.getByRole("button", { name: new RegExp(name) });
	await expect(item).toBeVisible();

	// Stored on the server: still there after a reload, and searchable.
	await page.reload();
	await goTo(page, "Contacts");
	await page.getByRole("searchbox", { name: "Search contacts" }).fill(name);
	await expect(page.getByRole("button", { name: new RegExp(name) })).toBeVisible();
	await page.getByRole("button", { name: new RegExp(name) }).click();
	await expect(page.getByRole("textbox", { name: "E-mail" })).toHaveValue(email);
});

test("creates a filter rule on the server", async ({ page }) => {
	const name = unique("Faturas");

	await settingsSection(page, "Filters");
	await page.getByRole("button", { name: "New rule" }).click();
	await page.getByRole("textbox", { name: "Rule name" }).fill(name);
	await page.getByRole("textbox", { name: "Value" }).fill("faturas@e2e.example");
	// The action folder, picked rather than taken from the default (the first folder of the user's own).
	await page.getByRole("button", { name: /^Folder\b/ }).click();
	await page.getByRole("listbox", { name: "Folder" }).getByRole("option", { name: "Projetos", exact: true }).click();
	await expect(page.getByRole("button", { name: /^Folder\b/ })).toHaveAccessibleName("Folder Projetos");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect(page.getByText("Filters saved on the server.")).toBeVisible();
	await expect(page.getByText(name)).toBeVisible();

	// The rule comes back from the ManageSieve server after a reload.
	await page.reload();
	await settingsSection(page, "Filters");
	await expect(page.getByText(name)).toBeVisible();
	await expect(page.getByText('Sender contains "faturas@e2e.example" → Move to Projetos')).toBeVisible();
});
