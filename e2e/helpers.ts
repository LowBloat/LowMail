import { expect, type Locator, type Page } from "@playwright/test";

/** Demo accounts of `lowmail demo` (seeded by internal/testserver). */
export const alice = { email: "alice@lowmail.test", password: "alice" };
export const bob = { email: "bob@lowmail.test", password: "bob" };

/** A subject no seeded message has, so tests can find their own mail. */
export function unique(prefix: string): string {
	return `${prefix} ${Date.now().toString(36)}${Math.floor(Math.random() * 1e4)}`;
}

/** Fills and submits the sign-in form. */
export async function submitSignIn(page: Page, user: { email: string; password: string }) {
	await page.goto("/");
	await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
	await page.getByRole("textbox", { name: "E-mail" }).fill(user.email);
	// Exact: the "Show password" toggle sits next to the field.
	await page.getByRole("textbox", { name: "Password", exact: true }).fill(user.password);
	await page.getByRole("button", { name: "Sign in" }).click();
}

export async function signIn(page: Page, user: { email: string; password: string }) {
	await submitSignIn(page, user);
	await expect(messageList(page, "Inbox")).toBeVisible();
}

/** The main rail: Mail, Contacts, Settings and the account menu. */
export function rail(page: Page): Locator {
	return page.getByRole("navigation", { name: "Main navigation" });
}

/**
 * The button that carries `name` as its own label. Icon buttons with a
 * tooltip sit inside the tooltip's trigger, which takes the same accessible
 * name from its content: this picks the labelled button, not the wrapper.
 */
export function labelled(scope: Page | Locator, name: string): Locator {
	return scope.getByRole("button", { name, exact: true }).and(scope.getByLabel(name, { exact: true }));
}

/** A button of the main rail: Compose, Mail, Contacts, Settings. */
export function railButton(page: Page, name: "Compose" | "Mail" | "Contacts" | "Settings"): Locator {
	return labelled(rail(page), name);
}

export async function goTo(page: Page, view: "Mail" | "Contacts" | "Settings") {
	await railButton(page, view).click();
}

/** The message list of the open folder (named after it). */
export function messageList(page: Page, folder: string): Locator {
	return page.getByRole("listbox", { name: folder, exact: true });
}

export function row(page: Page, folder: string, subject: string | RegExp): Locator {
	return messageList(page, folder).getByRole("option", { name: subject });
}

/** A folder of the folder tree. Its name may follow a Collapse/Expand
 * toggle and precede the unread counter. */
export function folder(page: Page, name: string): Locator {
	const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
	return page.getByRole("tree", { name: "Folders" }).getByRole("button", { name: new RegExp(`(^|\\s)${escaped}(\\s+\\d+)?$`) });
}

export async function openFolder(page: Page, name: string) {
	await folder(page, name).click();
	await expect(messageList(page, name)).toBeVisible();
}

/**
 * Searches the open folder for `query` and waits for the message to be
 * listed. The list only renders the rows in view, so a seeded message may
 * be out of the DOM once other messages come in before it: searching first
 * keeps its row rendered (and makes a missing row mean "not on the server").
 */
export async function findMessage(page: Page, folder: string, subject: string, query = subject) {
	const search = page.getByRole("combobox", { name: "Search mail" });
	await search.fill(query);
	await search.press("Enter");
	await expect(row(page, folder, subject)).toBeVisible();
}

/** Opens a message of the list and waits for the reader to show it. */
export async function openMessage(page: Page, folder: string, subject: string) {
	await row(page, folder, subject).click();
	await expect(page.getByRole("heading", { level: 1, name: subject })).toBeVisible();
}

/** The sanitized body of the open message (a sandboxed frame titled with the subject). */
export function messageBody(page: Page, subject: string): Locator {
	return page.locator(`iframe[title="${subject.replace(/"/g, '\\"')}"]`).contentFrame().locator("body");
}

/** The open message's "More actions" menu item with that name. */
export async function moreAction(page: Page, name: string) {
	await page.getByRole("button", { name: "More actions" }).click();
	await page.getByRole("menuitem", { name, exact: true }).click();
}

/** Types into the compose editor (an editable frame). */
export async function typeBody(page: Page, text: string) {
	const body = page.locator('iframe[title="Message body"]').contentFrame().locator("body");
	// The editable area's first line: a reply's quoted mail sits below it as a
	// part of its own, so a click in the middle of the frame may land there.
	await body.locator(".ProseMirror").click({ position: { x: 8, y: 8 } });
	await page.keyboard.press("Control+Home");
	await page.keyboard.type(text);
	await expect(body).toContainText(text);
}

/** Types a date and time into a date picker, part by part (12-hour clock). */
export async function typeDateTime(picker: Locator, at: Date) {
	const parts = { month: at.getMonth() + 1, day: at.getDate(), year: at.getFullYear(), hour: at.getHours() % 12 || 12, minute: at.getMinutes() };
	for (const [part, value] of Object.entries(parts)) {
		await picker.locator(`[data-segment="${part}"]`).click();
		await picker.page().keyboard.type(String(value).padStart(2, "0"));
	}
	await picker.locator('[data-segment="dayPeriod"]').press(at.getHours() < 12 ? "a" : "p");
}
