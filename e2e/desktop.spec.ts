/**
 * The interface as the native app shows it. Wails serves the same build from
 * wails.localhost, which Chromium takes for this machine: the page comes from
 * the web server and the test plays the Go backend (internal/desktop), passing
 * mail calls on to the web server's API.
 */
import { expect, test, type Page } from "@playwright/test";
import { alice, findMessage, messageBody, openMessage } from "./helpers";

const port = process.env.E2E_PORT ?? "18480";
const APP = `http://wails.localhost:${port}/`;
const SUBJECT = "New messages in #lowmail-dev";
const SITE = "https://slack.example/lowmail-dev";

type Args = Record<string, unknown>;

interface Backend {
	/** Every command called, but the mail calls, with its arguments. */
	calls: [command: string, args: Args][];
	/** The runtime's own calls (window, app), as `object.method`. */
	runtime: string[];
	/** Answers of commands; an answer may throw a backend error object. */
	answers: Record<string, (args: Args) => unknown>;
	emit(event: string, data: unknown): Promise<void>;
	called(command: string): Args[];
}

const endpoint = (port: number) => ({ host: "127.0.0.1", port, security: "none", acceptInvalidCerts: false });

async function start(page: Page): Promise<Backend> {
	const server = `http://127.0.0.1:${port}`;
	const post = (path: string, data: unknown) => page.request.post(`${server}/api/${path}`, { data, headers: { "x-lowmail": "1" } });
	const { account } = await (await post("login", alice)).json();
	const backend: Backend = {
		calls: [],
		runtime: [],
		answers: {
			app_version: () => "0.4.0",
			legacy_storage: () => ({}),
			accounts_list: () => [{ id: "a1", label: "", name: alice.email, email: alice.email, username: alice.email, imap: endpoint(143), smtp: endpoint(25), sieve: null, smtpAuth: true }],
			account_connect: () => account,
			startup_urls: () => [],
			desktop_settings: () => ({ closeToTray: true, autostart: false }),
			notifications_allowed: () => true,
			update_policy: () => ({ channel: "installer", canInstall: true, target: null }),
			update_check: () => null,
		},
		emit: (name, data) => page.evaluate((event) => (window as unknown as { _wails: { dispatchWailsEvent(e: unknown): void } })._wails.dispatchWailsEvent(event), { name, data }),
		called: (command) => backend.calls.filter(([c]) => c === command).map(([, args]) => args),
	};
	const parts = new Map<string, Buffer[]>();
	await page.route("**/wails/runtime", async (route) => {
		let body = route.request().postDataBuffer()!;
		// The runtime sends a large call in parts; the answer comes to the last.
		const headers = route.request().headers();
		const id = headers["x-wails-chunk-id"];
		if (id) {
			const sofar = [...(parts.get(id) ?? []), body];
			parts.set(id, sofar);
			if (sofar.length < Number(headers["x-wails-chunk-total"])) return route.fulfill({ status: 200 });
			parts.delete(id);
			body = Buffer.concat(sofar);
		}
		const { object, method, args } = JSON.parse(body.toString("utf8")) as { object: number; method: number; args: { methodName: string; args: [string, Args] } };
		// `json` would leave out the content type of `false` and `null`.
		const answer = (value: unknown, status = 200) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(value) });
		if (object !== 0) {
			backend.runtime.push(`${object}.${method}`);
			return answer(false);
		}
		expect(args.methodName).toBe("github.com/LowBloat/LowMail/internal/desktop.Service.Invoke");
		const [command, params] = args.args;
		const fail = (cause: { message: string }) => answer({ kind: "RuntimeError", message: cause.message, cause }, 422);
		if (command === "rpc") {
			const response = await post(`rpc/${params.method}`, params.params);
			const body = await response.json();
			return response.ok() ? answer(body) : fail(body);
		}
		backend.calls.push([command, params]);
		try {
			return await answer(backend.answers[command]?.(params) ?? null);
		} catch (e) {
			return fail(e as { message: string });
		}
	});
	return backend;
}

let backend: Backend;

test.beforeEach(async ({ page }) => {
	backend = await start(page);
	await page.goto(APP);
	await expect(page.getByRole("listbox", { name: "Inbox", exact: true })).toBeVisible();
});

// A call of the app may still be on its way when a test ends.
test.afterEach(({ page }) => page.unrouteAll({ behavior: "ignoreErrors" }));

test("links go to the system's browser, whatever the click", async ({ page }) => {
	await findMessage(page, "Inbox", SUBJECT);
	await openMessage(page, "Inbox", SUBJECT);
	const link = messageBody(page, SUBJECT).getByRole("link", { name: "#lowmail-dev" });
	await link.click();
	await link.click({ button: "middle" });
	await link.click({ modifiers: ["Control"] });
	await link.click({ modifiers: ["Shift"] });
	await expect.poll(() => backend.called("open_external")).toEqual(Array(4).fill({ url: SITE }));
	expect(page.context().pages()).toHaveLength(1);
	expect(page.url()).toBe(APP);
});

test("a link that does not open shows its address to copy", async ({ page }) => {
	await page.context().grantPermissions(["clipboard-read", "clipboard-write"], { origin: APP });
	backend.answers.open_external = () => {
		throw { kind: "internal", message: "The link could not be opened.", detail: "xdg-open: not found", code: "openFailed" };
	};
	await findMessage(page, "Inbox", SUBJECT);
	await openMessage(page, "Inbox", SUBJECT);
	await messageBody(page, SUBJECT).getByRole("link", { name: "#lowmail-dev" }).click();
	const dialog = page.getByRole("dialog", { name: "The link did not open" });
	await expect(dialog).toContainText("No app on this device opened it.");
	await expect(dialog.getByRole("textbox", { name: "Address" })).toHaveText(SITE);
	await dialog.getByRole("button", { name: "Copy" }).click();
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(SITE);
});

test("an address from another app opens the composer", async ({ page }) => {
	await expect.poll(() => backend.called("startup_urls")).toHaveLength(1);
	await backend.emit("open-url", "mailto:bob@lowmail.test?subject=Ol%C3%A1");
	await expect(page.getByRole("textbox", { name: "Subject" })).toHaveValue("Olá");
});

test("the title bar has the menus and moves the window", async ({ page }) => {
	const menus = page.getByRole("menubar", { name: "Application menu" });
	await page.keyboard.press("Alt");
	await expect(menus.getByRole("menuitem", { name: "File" })).toBeFocused();
	await page.keyboard.press("ArrowRight");
	await page.keyboard.press("ArrowDown");
	await expect(page.getByRole("menu")).toContainText("Reply all");
	await page.keyboard.press("ArrowRight");
	// The menu before it may still be fading out.
	await expect(page.getByRole("menu").and(page.locator('[data-state="open"]'))).toContainText("Dark theme");
	await page.keyboard.press("Escape");
	await expect(page.getByRole("menu")).toHaveCount(0);
	await page.keyboard.press("Escape");
	await expect(menus.getByRole("menuitem", { name: "View" })).not.toBeFocused();
	await expect(page.getByRole("banner")).toContainText(`LowMail — ${alice.email}`);

	await menus.getByRole("menuitem", { name: "Help" }).click();
	await page.getByRole("menuitem", { name: "Documentation" }).click();
	await expect.poll(() => backend.called("open_external")).toEqual([{ url: "https://github.com/LowBloat/LowMail#readme" }]);

	// Window calls are object 6 of the runtime: each button makes one of its own.
	const made = new Set<string>();
	for (const act of [
		() => page.getByRole("button", { name: "Minimize" }).click(),
		() => page.getByRole("button", { name: "Maximize" }).click(),
		() => page.getByRole("button", { name: "Close", exact: true }).click(),
	]) {
		backend.runtime = [];
		await act();
		await expect.poll(() => backend.runtime.filter((c) => c.startsWith("6.")).length).toBeGreaterThan(0);
		made.add(backend.runtime.find((c) => c.startsWith("6."))!);
	}
	expect(made.size).toBe(3);
	const maximize = [...made][1];
	backend.runtime = [];
	await page.getByRole("banner").locator("img").dblclick();
	await expect.poll(() => backend.runtime).toContain(maximize);
	// Wails drags the window by this property; the controls opt out.
	const draggable = (selector: string) => page.locator(selector).first().evaluate((el) => getComputedStyle(el).getPropertyValue("--wails-draggable").trim());
	expect(await draggable("header")).toBe("drag");
	expect(await draggable("header [role='menuitem']")).toBe("no-drag");
	expect(await draggable("header button[data-kind='close']")).toBe("no-drag");
});

test("in the smallest window the title stays clear of the menus", async ({ page }) => {
	const connect = backend.answers.account_connect;
	backend.answers.account_connect = (args) => ({ ...(connect(args) as object), email: "a.rather.long.address@department.example.org" });
	await page.setViewportSize({ width: 720, height: 480 });
	await page.reload();
	await expect(page.getByRole("banner")).toContainText("a.rather.long.address");
	const help = (await page.getByRole("menuitem", { name: "Help" }).boundingBox())!;
	const title = (await page.getByRole("banner").getByText("LowMail", { exact: true }).boundingBox())!;
	expect(title.x).toBeGreaterThanOrEqual(help.x + help.width);
});

test("a refused account says so where it can be seen", async ({ page }) => {
	backend.answers.account_test = () => {
		throw { kind: "auth", message: "The server refused the name or password.", code: "authFailed" };
	};
	await page.getByRole("menuitem", { name: "File" }).click();
	await page.getByRole("menuitem", { name: "Add account" }).click();
	const dialog = page.getByRole("dialog", { name: "Add account" });
	await dialog.getByRole("textbox", { name: "E-mail" }).fill("bob@lowmail.test");
	await dialog.getByRole("textbox", { name: "Password" }).fill("wrong");
	backend.answers.account_discover = () => ({ id: "", label: "", name: "", email: "bob@lowmail.test", username: "bob@lowmail.test", imap: endpoint(143), smtp: endpoint(25), sieve: null, smtpAuth: true });
	await dialog.getByRole("button", { name: "Connect" }).click();
	await expect(dialog.getByRole("alert")).toBeInViewport({ ratio: 0.9 });
});

test("an update installs after the held messages went out, and they are held again if it fails", async ({ page }) => {
	await page.setViewportSize({ width: 720, height: 480 });
	const notes = `## Better\n- Links open. See https://slack.example/notes.${"\n- Something else".repeat(30)}`;
	let fails = true;
	Object.assign(backend.answers, {
		update_check: () => ({ version: "9.9.9", notes }),
		update_download: () => ({ version: "9.9.9", notes }),
		update_install: () => {
			if (fails) throw { kind: "internal", message: "Could not install the update.", code: "updateInstall" };
			return null;
		},
	});
	await page.getByLabel("Restart to update to 9.9.9").click({ timeout: 20_000 });
	const dialog = page.getByRole("dialog", { name: "LowMail 9.9.9 is available" });
	await dialog.getByRole("link", { name: "https://slack.example/notes" }).click();
	await expect.poll(() => backend.called("open_external")).toEqual([{ url: "https://slack.example/notes" }]);

	backend.calls = [];
	await dialog.getByRole("button", { name: "Restart now" }).click();
	await expect(dialog.getByRole("alert").filter({ hasText: "The update could not be installed." })).toBeInViewport({ ratio: 0.9 });
	const steps = () => backend.calls.map(([c]) => c).filter((c) => /^(outbox|update_install)/.test(c));
	expect(steps()).toEqual(["outbox_close", "update_install", "outbox_open"]);

	fails = false;
	backend.calls = [];
	await dialog.getByRole("button", { name: "Restart now" }).click();
	await expect.poll(steps).toEqual(["outbox_close", "update_install"]);
});

test("the first start brings the interface state of the previous version", async ({ page }) => {
	await page.evaluate(() => localStorage.clear());
	backend.calls = [];
	backend.answers.legacy_storage = () => ({ "ca-scheme": '"dark"', "lowmail.folders.width": "333", other: "x" });
	await page.reload();
	await expect(page.getByRole("listbox", { name: "Inbox", exact: true })).toBeVisible();
	const stored = await page.evaluate(() => ({ ...localStorage }));
	expect(stored["lowmail.folders.width"]).toBe("333");
	expect(stored.other).toBeUndefined();
	// Once: the page that read it started over with the entries in place.
	expect(backend.called("legacy_storage")).toHaveLength(1);
	await page.reload();
	await expect(page.getByRole("listbox", { name: "Inbox", exact: true })).toBeVisible();
	expect(backend.called("legacy_storage")).toHaveLength(1);
});

test("a file is handed over in base64", async ({ page }) => {
	backend.answers.upload = () => ({ id: "u1", filename: "olá.txt", contentType: "text/plain", size: 4 });
	await page.keyboard.press("c");
	await expect(page.getByRole("textbox", { name: "Subject" })).toBeVisible();
	await page.locator('input[type="file"][multiple]:not([accept])').setInputFiles({ name: "olá.txt", mimeType: "text/plain", buffer: Buffer.from("oi!\n") });
	await expect.poll(() => backend.called("upload")).toEqual([{ accountId: "a1", filename: "olá.txt", contentType: "text/plain", data: "b2khCg==" }]);
});

test("files can be dropped anywhere on the message, and one that is refused keeps none of the others out", async ({ page }) => {
	backend.answers.upload = ({ filename }) => {
		if (filename === "b.txt") throw { kind: "tooLarge", message: "Files can have at most 50 MB." };
		return { id: `u-${filename}`, filename, contentType: "text/plain", size: 3 };
	};
	await page.keyboard.press("c");
	const subject = page.getByRole("textbox", { name: "Subject" });
	await expect(subject).toBeVisible();
	// The runtime of Wails listens on the window and refuses files there.
	const refused = await subject.evaluate((el) => {
		let refused = false;
		document.documentElement.addEventListener("dragover", () => (refused = true));
		const files = new DataTransfer();
		for (const name of ["a.txt", "b.txt", "c.txt"]) files.items.add(new File(["oi!"], name, { type: "text/plain" }));
		const fire = (type: string) => el.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer: files }));
		fire("dragenter");
		refused = fire("dragover") || refused;
		fire("drop");
		return refused;
	});
	expect(refused).toBe(false);
	await expect(page.getByRole("button", { name: "Remove a.txt" })).toBeVisible();
	await expect(page.getByRole("button", { name: "Remove c.txt" })).toBeVisible();
	await expect(page.getByRole("button", { name: "Remove b.txt" })).toHaveCount(0);
	await expect(page.getByRole("status").or(page.getByRole("alert")).filter({ hasText: "b.txt" })).toContainText("at most 50 MB");
});

test("an attachment that is not opened says why", async ({ page }) => {
	backend.answers.attachment_open = () => {
		throw { kind: "invalid", message: "It can run programs.", code: "fileRuns" };
	};
	const subject = "Contrato revisado em anexo";
	await findMessage(page, "Inbox", subject);
	await openMessage(page, "Inbox", subject);
	await page.getByRole("listitem").filter({ hasText: "contrato-revisado.pdf" }).getByRole("button", { name: "Open" }).click();
	await expect(page.getByText("This kind of file can run programs on the computer")).toBeVisible();
	expect(backend.called("attachment_open")).toHaveLength(1);
});

test("a large file is handed over in pieces", async ({ page }) => {
	const size = 9 * 1024 * 1024;
	backend.answers.upload = ({ more }) => (more ? null : { id: "u2", filename: "big.bin", contentType: "application/octet-stream", size });
	await page.keyboard.press("c");
	await expect(page.getByRole("textbox", { name: "Subject" })).toBeVisible();
	await page.locator('input[type="file"][multiple]:not([accept])').setInputFiles({ name: "big.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(size, 7) });
	await expect(page.getByRole("button", { name: "Remove big.bin" })).toBeVisible();
	const calls = backend.called("upload") as { transfer: string; more: boolean; data: string }[];
	expect(calls.map((c) => c.more)).toEqual([true, true, false]);
	expect(new Set(calls.map((c) => c.transfer)).size).toBe(1);
	expect(Buffer.concat(calls.map((c) => Buffer.from(c.data, "base64"))).equals(Buffer.alloc(size, 7))).toBe(true);
});

test("the webmail never loads the native bridge", async ({ page, browser }) => {
	void page;
	const context = await browser.newContext({ serviceWorkers: "block" });
	try {
		const web = await context.newPage();
		const scripts: Promise<string>[] = [];
		web.on("response", (r) => r.request().resourceType() === "script" && scripts.push(r.text()));
		await web.goto(`http://127.0.0.1:${port}/`);
		await expect(web.getByRole("heading", { name: "Sign in" })).toBeVisible();
		await web.waitForLoadState("networkidle");
		expect(scripts.length).toBeGreaterThan(0);
		for (const text of await Promise.all(scripts)) expect(text.includes("wails:drag")).toBe(false);
	} finally {
		await context.close();
	}
});
