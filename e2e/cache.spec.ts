import { expect, test, type Page, type Request } from "@playwright/test";
import { alice, bob, goTo, messageList, row, signIn, unique } from "./helpers";
import { deliver, plainMail } from "./smtp";

// The e2e server runs with LOWMAIL_CACHE=session (playwright.config.ts): each
// session keeps a local copy of the mail it has seen, with a full-text index.

test.beforeEach(async ({ page }) => {
	await signIn(page, alice);
	// The first page of the inbox is in the copy once it is listed.
	await expect(messageList(page, "Inbox").getByRole("option").first()).toBeVisible();
});

function cachedCall(request: Request) {
	return request.postDataJSON()?.cached === true;
}

/** Holds the server's own answers to `method` (not the copy's) until released. */
async function holdServer(page: Page, method: string) {
	let release = () => {};
	const released = new Promise<void>((resolve) => (release = resolve));
	await page.route(`**/api/rpc/${method}`, async (route) => {
		if (cachedCall(route.request())) return route.continue();
		await released;
		await route.continue();
	});
	return release;
}

async function search(page: Page, text: string) {
	const box = page.getByRole("combobox", { name: "Search mail" });
	await box.fill(text);
	await box.press("Enter");
}

test("a search of every folder shows results from the local index before the server answers", async ({ page }) => {
	const release = await holdServer(page, "messages.searchAll");
	const fromIndex = page.waitForResponse((r) => r.url().endsWith("/api/rpc/messages.searchAll") && cachedCall(r.request()) && r.ok());
	await search(page, "in:all Atlas");
	const answer = await (await fromIndex).json();
	expect(answer.some((m: { subject: string }) => m.subject === "Kickoff do projeto Atlas")).toBe(true);
	// The server has not answered yet: the row comes from the index.
	await expect(row(page, "Results in every folder", "Kickoff do projeto Atlas")).toBeVisible();
	const fromServer = page.waitForResponse((r) => r.url().endsWith("/api/rpc/messages.searchAll") && !cachedCall(r.request()));
	release();
	await fromServer;
	await expect(row(page, "Results in every folder", "Kickoff do projeto Atlas")).toBeVisible();
	await expect(row(page, "Results in every folder", "Testando o LowMail")).toHaveCount(0);
});

test("a folder search and its operators answer from the index first", async ({ page }) => {
	const release = await holdServer(page, "messages.list");
	await search(page, "subject:Atlas");
	await expect(row(page, "Inbox", "Kickoff do projeto Atlas")).toBeVisible();
	await expect(row(page, "Inbox", "Testando o LowMail")).toHaveCount(0);
	// Words match from their start ("Atl" finds "Atlas") and ignore accents.
	await search(page, "reuniao");
	await expect(row(page, "Inbox", "Reunião de planejamento – Q4")).toBeVisible();
	release();
	await search(page, "no message talks about this zxqv");
	await expect(page.getByText("Nothing found")).toBeVisible();
});

test("new mail keeps the selection and the place in a folder the copy holds only a part of", async ({ page }) => {
	// The copy has the newest three, as after a first look at a large folder, and answers before the server.
	await page.route("**/api/rpc/messages.list", async (route) => {
		if (!cachedCall(route.request())) return void setTimeout(() => route.continue(), 1000);
		const response = await route.fetch();
		const found = await response.json();
		await route.fulfill({ response, json: found && { ...found, uids: found.uids.slice(0, 3), total: 3, threads: found.threads?.slice(0, 1) ?? null } });
	});
	const selected = page.getByText(/^\d+ selected$/);
	await page.keyboard.press("Control+a");
	const before = await selected.textContent();
	expect(parseInt(before!)).toBeGreaterThan(5);

	const subject = unique("Chegou agora");
	const answered = page.waitForResponse(async (r) => r.url().endsWith("/api/rpc/messages.list") && !cachedCall(r.request()) && (await r.text()).includes(subject));
	await deliver(bob, bob.email, alice.email, plainMail(`Bob <${bob.email}>`, alice.email, subject, "Oi."));
	await answered;
	await expect(row(page, "Inbox", subject)).toBeVisible();
	await expect(selected).toHaveText(before!);
});

test("settings show the copy, its size, and clear it", async ({ page }) => {
	await goTo(page, "Settings");
	await page.getByRole("navigation", { name: "Settings" }).getByRole("button", { name: "General", exact: true }).click();
	await expect(page.getByText("Local copy of the mail")).toBeVisible();
	const keep = page.getByRole("switch", { name: "Keep a copy on the server for faster search" });
	await expect(keep).toBeChecked();
	await expect(page.getByText("deleted when you sign out")).toBeVisible();
	await expect(page.getByText(/\d+ messages, \d+ saved in full/)).toBeVisible();
	await page.getByRole("button", { name: "Clear copy" }).click();
	await expect(page.getByText("The local copy was cleared.")).toBeVisible();
	await expect(page.getByText("0 messages, 0 saved in full")).toBeVisible();

	// Turned off, the list comes from the server alone.
	await keep.click();
	await expect(keep).not.toBeChecked();
	await expect(page.getByText("Space for opened messages")).toHaveCount(0);
	const cachedLists: Request[] = [];
	page.on("request", (r) => {
		if (r.url().endsWith("/api/rpc/messages.list") && cachedCall(r)) cachedLists.push(r);
	});
	await goTo(page, "Mail");
	await search(page, "Atlas");
	await expect(row(page, "Inbox", "Kickoff do projeto Atlas")).toBeVisible();
	expect(cachedLists).toHaveLength(0);
	// On again for the other tests' sessions.
	await goTo(page, "Settings");
	await keep.click();
	await expect(keep).toBeChecked();
});
