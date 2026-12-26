/** Links in messages and in the composer, in the webmail: they open in a new tab. */
import { expect, test, type Page } from "@playwright/test";
import { alice, findMessage, messageBody, openMessage, railButton, signIn } from "./helpers";

// The answers changed below must reach the page, not a service worker.
test.use({ serviceWorkers: "block" });

const SUBJECT = "New messages in #lowmail-dev";
const SITE = "https://slack.example/lowmail-dev";

/** Safari, whose engine needs `allow-scripts` on frames for the app's listeners. */
const SAFARI = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Safari/605.1.15";

/** The outside world: every page of a `.example` site is a blank one. */
async function offline(page: Page) {
	await page.context().route(/^https?:\/\/[^/]+\.example\//, (route) => route.fulfill({ contentType: "text/html", body: "<title>outside</title>" }));
}

/** Shows `html` as the body of every message opened from now on. */
async function messagesWith(page: Page, html: string, remoteContent = false) {
	await page.route("**/api/rpc/messages.get", async (route) => {
		const response = await route.fetch();
		await route.fulfill({ response, json: { ...(await response.json()), html, remoteContent } });
	});
}

test.beforeEach(async ({ page }) => {
	await offline(page);
	await signIn(page, alice);
	await findMessage(page, "Inbox", SUBJECT);
});

test("every way of clicking a link opens a new tab", async ({ page }) => {
	await openMessage(page, "Inbox", SUBJECT);
	const link = messageBody(page, SUBJECT).getByRole("link", { name: "#lowmail-dev" });
	await expect(link).toHaveAttribute("title", SITE);
	const app = page.url();
	for (const options of [{}, { button: "middle" }, { modifiers: ["Control"] }, { modifiers: ["Shift"] }] as const) {
		const opened = page.context().waitForEvent("page");
		await link.click(options as Parameters<typeof link.click>[0]);
		const tab = await opened;
		await expect.poll(() => tab.url()).toBe(SITE);
		expect(await tab.evaluate(() => window.opener)).toBeNull();
		await tab.close();
	}
	// From the keyboard too, and the app stays where it was.
	const opened = page.context().waitForEvent("page");
	await link.press("Enter");
	await expect.poll(async () => (await opened).url()).toBe(SITE);
	expect(page.url()).toBe(app);
	await expect(messageBody(page, SUBJECT)).toContainText("5 unread messages");
});

test("a link to another site than its text asks first", async ({ page }) => {
	const subject = "Documento compartilhado: contrato.pdf";
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);
	const link = messageBody(page, subject).getByRole("link", { name: "https://arquivos.example/s/abc123" });

	await link.click();
	const question = page.getByRole("alertdialog", { name: "This link goes to another site" });
	await expect(question).toContainText("arquivos-login.example");
	await question.getByRole("button", { name: "Cancel" }).click();
	await expect(question).toHaveCount(0);
	expect(page.context().pages()).toHaveLength(1);

	await link.click({ button: "middle" });
	const opened = page.context().waitForEvent("page");
	await question.getByRole("button", { name: "Open anyway" }).click();
	await expect.poll(async () => (await opened).url()).toBe("https://arquivos-login.example/s/abc123");
});

test("e-mail links open the composer, anchors scroll and unknown links are explained", async ({ page }) => {
	await messagesWith(
		page,
		`<p><a href="mailto:suporte@slack.example?subject=Ajuda">write to us</a> <a href="#end">to the end</a> <a href="ftp://files.example/x">files</a> <a href="//slack.example/bare">bare</a></p><p style="height:3000px"></p><p id="end">The end</p>`,
	);
	await openMessage(page, "Inbox", SUBJECT);
	const body = messageBody(page, SUBJECT);

	await body.getByRole("link", { name: "to the end" }).click();
	await expect(body.getByText("The end", { exact: true })).toBeInViewport();

	await body.getByRole("link", { name: "files" }).click();
	const refused = page.getByRole("dialog", { name: "LowMail does not open this link" });
	await expect(refused.getByRole("textbox", { name: "Address" })).toHaveText("ftp://files.example/x");
	await expect(refused.getByRole("button", { name: "Copy" })).toBeVisible();
	await refused.getByRole("button", { name: "Close", exact: true }).last().click();
	await expect(refused).toHaveCount(0);

	const opened = page.context().waitForEvent("page");
	await body.getByRole("link", { name: "bare" }).click();
	const tab = await opened;
	await expect.poll(() => tab.url()).toBe("https://slack.example/bare");
	await tab.close();

	await body.getByRole("link", { name: "write to us" }).click();
	await expect(page.getByRole("button", { name: "Remove suporte@slack.example" })).toBeVisible();
	await expect(page.getByRole("textbox", { name: "Subject" })).toHaveValue("Ajuda");
});

test("links work while an image of the message is still loading", async ({ page }) => {
	await messagesWith(page, `<img src="https://slow.example/banner.png" width="10" height="10"><p><a href="${SITE}">open</a></p>`, true);
	await page.context().route("https://slow.example/**", () => {
		// Never answered: the frame's load event does not come.
	});
	await openMessage(page, "Inbox", SUBJECT);
	const asked = page.waitForRequest("https://slow.example/banner.png");
	await page.getByRole("button", { name: "Show images" }).first().click();
	await asked;
	const opened = page.context().waitForEvent("page");
	await messageBody(page, SUBJECT).getByRole("link", { name: "open" }).click();
	await expect.poll(async () => (await opened).url()).toBe(SITE);
});

test("in the composer a click edits a link, Ctrl or the middle button opens it", async ({ page }) => {
	await railButton(page, "Compose").click();
	const text = page.locator('iframe[title="Message body"]').contentFrame().locator(".ProseMirror");
	await text.click();
	await page.keyboard.press("Control+k");
	const dialog = page.getByRole("dialog", { name: "Insert link" });
	await dialog.getByRole("textbox", { name: "Address (URL or e-mail)" }).fill("slack.example/lowmail-dev");
	await dialog.getByRole("textbox", { name: "Text to show" }).fill("our channel");
	await dialog.getByRole("button", { name: "Insert", exact: true }).click();
	const link = text.getByRole("link", { name: "our channel" });

	await link.click();
	await expect(page.locator("dialog[open]")).toHaveCount(0);
	expect(page.context().pages()).toHaveLength(1);
	for (const options of [{ modifiers: ["Control"] }, { button: "middle" }] as const) {
		const opened = page.context().waitForEvent("page");
		await link.click(options as Parameters<typeof link.click>[0]);
		const tab = await opened;
		await expect.poll(() => tab.url()).toBe(SITE);
		await tab.close();
	}
	await expect(text).toContainText("our channel");
});

test.describe("where frames need allow-scripts (WebKit)", () => {
	test.use({ userAgent: SAFARI });

	/** Every way markup can run a script, each with its own mark. */
	const HOSTILE = `
		<script>top.ran.push("script")</script>
		<img src="data:image/png;base64,bad" onerror="top.ran.push('onerror')">
		<svg onload="top.ran.push('svg')"><a href="javascript:top.ran.push('svg link')"><text y="20">svg link</text></a></svg>
		<details open ontoggle="top.ran.push('ontoggle')"><summary>s</summary></details>
		<iframe srcdoc="<script>top.ran.push('frame')</script>"></iframe>
		<object data="data:text/html,<script>top.ran.push('object')</script>"></object>
		<style onload="top.ran.push('style')">p{color:red}</style>
		<p><a href="javascript:void top.ran.push('link')">link</a></p>
		<p><a href="javascript:void top.ran.push('blank')" target="_blank">blank</a></p>
		<p><button onclick="top.ran.push('onclick')">button</button></p>
		<form action="javascript:void top.ran.push('form')"><button>submit</button></form>`;

	test("the frame's own policy keeps every script out", async ({ page }) => {
		// Without the server's policy on the page, which the frame would
		// inherit: the frame's own is what is tested.
		await page.route(
			(url) => url.pathname === "/",
			async (route) => {
				const response = await route.fetch();
				const headers = { ...response.headers() };
				delete headers["content-security-policy"];
				await route.fulfill({ response, headers });
			},
		);
		await page.reload();
		await messagesWith(page, `<p id="mail">the message</p>`);
		await findMessage(page, "Inbox", SUBJECT);
		await openMessage(page, "Inbox", SUBJECT);
		const frame = page.locator(`iframe[title="${SUBJECT}"]`);
		await expect(frame).toHaveAttribute("sandbox", "allow-same-origin allow-scripts");

		/** The app's own frame with a hostile body, without the app's
		 * listeners, and what ran after every part of it was clicked. */
		const ran = async (policy: boolean) => {
			await page.evaluate(
				([title, hostile, policy]) => {
					(window as unknown as { ran: string[] }).ran = [];
					document.getElementById("hostile")?.remove();
					const real = document.querySelector<HTMLIFrameElement>(`iframe[title="${title}"]`)!;
					const copy = document.createElement("iframe");
					copy.id = "hostile";
					copy.setAttribute("sandbox", real.getAttribute("sandbox")!);
					copy.style.cssText = "position:fixed;inset:0;width:100%;height:100%;z-index:9999;background:white";
					let doc = real.srcdoc.replace('<p id="mail">the message</p>', () => hostile as string);
					if (!policy) doc = doc.replace(/<meta http-equiv="Content-Security-Policy"[^>]*>/, "");
					copy.srcdoc = doc;
					document.body.append(copy);
				},
				[SUBJECT, HOSTILE, policy] as const,
			);
			const body = page.locator("#hostile").contentFrame().locator("body");
			for (const target of [body.getByText("svg link"), body.getByText("link", { exact: true }), body.getByText("blank"), body.getByRole("button", { name: "button" }), body.getByRole("button", { name: "submit" })]) {
				await target.click({ force: true, timeout: 5_000 });
			}
			await page.waitForTimeout(500);
			return page.evaluate(() => (window as unknown as { ran: string[] }).ran);
		};

		expect(await ran(true)).toEqual([]);
		// The same frame without its policy, to see that the test would notice.
		expect(await ran(false)).toEqual(expect.arrayContaining(["script", "onerror", "svg", "link", "onclick"]));
	});

	test("links open as elsewhere", async ({ page }) => {
		await openMessage(page, "Inbox", SUBJECT);
		const opened = page.context().waitForEvent("page");
		await messageBody(page, SUBJECT).getByRole("link", { name: "#lowmail-dev" }).click();
		await expect.poll(async () => (await opened).url()).toBe(SITE);
	});
});
