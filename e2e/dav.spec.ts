import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { alice, findMessage, goTo, labelled, openMessage, rail, signIn, unique } from "./helpers";

/**
 * dav: the Agenda, invitations filed in the calendar and contacts synced
 * with the demo's CalDAV/CardDAV server (internal/testserver),
 * which `lowmail demo` offers to every user (LOWMAIL_DAV_URL).
 */
const davBase = `http://127.0.0.1:${process.env.E2E_DAV_PORT ?? "15232"}`;
const auth = `Basic ${Buffer.from(`${alice.email}:${alice.password}`).toString("base64")}`;
const book = `/dav/addressbooks/${alice.email}/contatos/`;

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
});

async function openAgenda(page: Page) {
	await labelled(rail(page), "Agenda").click();
	await expect(page.getByRole("button", { name: "Today", exact: true })).toBeVisible();
}

function agendaEvent(page: Page, text: string | RegExp) {
	return page.getByTestId("agenda-event").filter({ hasText: text });
}

/** The Agenda's list of the coming days. */
async function showList(page: Page) {
	await page
		.getByRole("radio")
		.filter({ hasText: /^\s*List\s*$/ })
		.click();
}

/** The cards of the demo address book whose text contains `needle`. */
async function cardsWith(request: APIRequestContext, needle: string): Promise<string[]> {
	const list = await request.fetch(`${davBase}${book}`, { method: "PROPFIND", headers: { Authorization: auth, Depth: "1" } });
	const hrefs = [...(await list.text()).matchAll(/<d:href>([^<]+\.vcf)<\/d:href>/g)].map((m) => m[1]);
	const found: string[] = [];
	for (const href of hrefs) {
		const card = await request.get(`${davBase}${href}`, { headers: { Authorization: auth } });
		if ((await card.text()).includes(needle)) found.push(href);
	}
	return found;
}

test("shows the calendars in the agenda and edits an event", async ({ page }) => {
	await openAgenda(page);
	// The seeded events arrive with the first sync, a moment after sign-in.
	await expect(agendaEvent(page, "Reunião de planejamento").first()).toBeVisible({ timeout: 20_000 });

	await showList(page);
	await expect(agendaEvent(page, "1:1 com Carlos").first()).toBeVisible();
	await expect(agendaEvent(page, "Aniversário da Ana").first()).toContainText("All day");

	// A new event: saved on the server and listed.
	const title = unique("Consulta");
	await page.getByRole("button", { name: "New event" }).click();
	const dialog = page.getByRole("dialog", { name: "New event" });
	await dialog.getByRole("textbox", { name: "Title" }).fill(title);
	await dialog.getByRole("textbox", { name: "Place" }).fill("Clínica Centro");
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect(page.getByText("Event saved.")).toBeVisible();
	await expect(agendaEvent(page, title)).toContainText("Clínica Centro");

	// Changed, then deleted.
	await agendaEvent(page, title).click();
	const edit = page.getByRole("dialog", { name: "Edit event" });
	await edit.getByRole("textbox", { name: "Title" }).fill(`${title} (retorno)`);
	await edit.getByRole("button", { name: "Save", exact: true }).click();
	await expect(agendaEvent(page, `${title} (retorno)`)).toBeVisible();
	await agendaEvent(page, `${title} (retorno)`).click();
	await page.getByRole("dialog", { name: "Edit event" }).getByRole("button", { name: "Delete", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Delete", exact: true }).click();
	await expect(page.getByText("Event deleted.")).toBeVisible();
	await expect(agendaEvent(page, title)).toHaveCount(0);
});

test("accepting an invitation puts it in the calendar", async ({ page }) => {
	const subject = "Convite: Workshop de integração";
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);
	const card = page.getByRole("region", { name: "Calendar invitation" });
	await expect(card).toBeVisible();
	const sent = page.waitForResponse((r) => r.url().endsWith("/api/rpc/calendar.respond") && r.ok());
	await card.getByRole("button", { name: "Yes", exact: true }).click();
	const answer = await (await sent).json();
	expect(answer.calendar?.type).toBe("saved");
	await expect(card.getByTestId("invite-in-calendar")).toBeVisible();

	await openAgenda(page);
	await showList(page);
	await expect(agendaEvent(page, "Workshop de integração")).toContainText("Northwind, sala 5");
});

test("contacts sync both ways with the address book", async ({ page, request }) => {
	await goTo(page, "Contacts");
	// The server's cards, after the first sync.
	await expect(page.getByRole("button", { name: /Emily Chen/ })).toBeVisible({ timeout: 20_000 });
	await expect(page.getByTestId("contacts-sync")).toContainText("Contatos");

	// Made here: uploaded to the address book shortly after.
	const name = unique("Rafaela");
	await labelled(page, "New contact").click();
	await page.getByRole("textbox", { name: "Name" }).fill(name);
	await page.getByRole("textbox", { name: "E-mail" }).fill(`${name.split(" ")[1]}@e2e.example`);
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect(page.getByText("Contact saved.")).toBeVisible();
	await expect.poll(() => cardsWith(request, `FN:${name}`), { timeout: 20_000 }).toHaveLength(1);

	// Made on the server: here after a sync.
	const other = unique("Tiago");
	const put = await request.put(`${davBase}${book}${other.split(" ")[1]}.vcf`, {
		headers: { Authorization: auth, "Content-Type": "text/vcard", "If-None-Match": "*" },
		data: `BEGIN:VCARD\r\nVERSION:3.0\r\nUID:${other.split(" ")[1]}\r\nFN:${other}\r\nEMAIL:${other.split(" ")[1]}@e2e.example\r\nEND:VCARD\r\n`,
	});
	expect(put.status()).toBe(201);
	await page.getByTestId("contacts-sync").getByRole("button", { name: "Sync now" }).click();
	await expect(page.getByRole("button", { name: new RegExp(other) })).toBeVisible();
});

test("on a phone, an event without a title says so where it can be seen", async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await openAgenda(page);
	await page.getByRole("button", { name: "New event" }).click();
	const dialog = page.getByRole("dialog", { name: "New event" });
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect(dialog.getByRole("alert")).toBeInViewport({ ratio: 1 });
});
