// Drives an installed LowMail on Windows through its WebView2 DevTools port,
// against the test mail server (cmd/lowmail-testserver).
//
//   bun packaging/test/windows-app.mjs <port> add-account <imap> <smtp> <sieve>
//       saves alice's account, whose servers listen on these ports, the way
//       the setup page of the Tauri builds did, and waits for her inbox
//   bun packaging/test/windows-app.mjs <port> inbox
//       waits for the inbox, which must be on screen as soon as it is there,
//       opens its first message and pinches on the touchpad, which must not
//       magnify the window
//   bun packaging/test/windows-app.mjs <port> link <file>
//       clicks a link in a message with the mouse: its address must reach the
//       file, which the app was started with as LOWMAIL_LINKS_FILE, once, and
//       the window must stay on the app's page
//   bun packaging/test/windows-app.mjs <port> compose <subject>
//       waits for the editor a mailto: link opened
import { existsSync, readFileSync, rmSync } from "node:fs";

const [port, step, ...args] = process.argv.slice(2);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function connect() {
	for (let i = 0; i < 60; i++) {
		const pages = await fetch(`http://127.0.0.1:${port}/json`)
			.then((r) => r.json())
			.catch(() => []);
		const page = pages.find((p) => p.type === "page" && p.webSocketDebuggerUrl);
		if (page) {
			console.log(`Page: ${page.url}`);
			const ws = new WebSocket(page.webSocketDebuggerUrl);
			await new Promise((resolve, reject) => ((ws.onopen = resolve), (ws.onerror = reject)));
			return ws;
		}
		await sleep(1000);
	}
	throw new Error(`No page to debug on port ${port}`);
}

const ws = await connect();
let seq = 0;
const pending = new Map();
ws.onmessage = (m) => {
	const msg = JSON.parse(m.data);
	pending.get(msg.id)?.(msg);
	pending.delete(msg.id);
};

function send(method, params) {
	const id = ++seq;
	return new Promise((resolve) => {
		pending.set(id, resolve);
		ws.send(JSON.stringify({ id, method, params }));
	});
}

async function run(code) {
	const r = await send("Runtime.evaluate", { expression: `(async () => { ${code} })()`, awaitPromise: true, returnByValue: true });
	if (r.error || r.result?.exceptionDetails) throw new Error(JSON.stringify(r.error ?? r.result.exceptionDetails).slice(0, 800));
	return r.result?.result?.value;
}

/** Evaluates `code` until it returns something, or fails with what the page shows. */
async function until(what, code) {
	for (let i = 0; i < 300; i++) {
		const value = await run(code).catch(() => undefined);
		if (value) return value;
		await sleep(300);
	}
	const text = await run("return document.body.innerText.slice(0, 1000);").catch((e) => String(e));
	throw new Error(`${what}. The page shows:\n${text}`);
}

const inbox = () => until("The inbox did not load", `return document.querySelectorAll("[role=option]").length;`);

if (step === "add-account") {
	const [imap, smtp, sieve] = args.map(Number);
	const host = (port) => ({ host: "127.0.0.1", port, security: "none", acceptInvalidCerts: false });
	const account = {
		id: "",
		label: "",
		name: "Alice",
		email: "alice@lowmail.test",
		username: "alice@lowmail.test",
		imap: host(imap),
		smtp: host(smtp),
		sieve: host(sieve),
		smtpAuth: true,
	};
	await until("The page did not start", `return !!window.__TAURI_INTERNALS__ && document.body.innerText.trim() !== "";`);
	const save = JSON.stringify({ account, password: "alice" });
	await run(`await window.__TAURI_INTERNALS__.invoke("account_test", ${save}); await window.__TAURI_INTERNALS__.invoke("account_save", ${save});`);
	await run("location.reload();").catch(() => {});
	console.log(`OK: account saved, ${await inbox()} messages listed`);
} else if (step === "inbox") {
	const rows = await inbox();
	// The window opens, maximized, when the page has drawn itself, not when the
	// app gives up waiting for that (5 s). The page counts as visible before.
	const seen = Date.now();
	const isMaximised = `return (await fetch("/wails/runtime", {
		method: "POST", headers: { "Content-Type": "application/json", "x-wails-client-id": "test" },
		body: JSON.stringify({ object: 6, method: 14, args: {} }) })).json();`;
	while ((await run(isMaximised)) !== true) {
		if (Date.now() - seen > 1000) throw new Error("The inbox is there, but the window is not");
		await sleep(100);
	}
	await run(`document.querySelector("[role=option]").click();`);
	const text = await until("The message did not open", `return document.querySelector("iframe.lm-frame")?.contentDocument?.body?.innerText.trim().slice(0, 200);`);
	// A pinch on the touchpad must not magnify the window, title bar and all.
	await send("Input.synthesizePinchGesture", { x: 300, y: 300, scaleFactor: 2, gestureSourceType: "mouse" });
	const scale = await run("return visualViewport.scale;");
	if (scale !== 1) throw new Error(`A pinch magnifies the window ${scale} times`);
	console.log(`OK: ${rows} messages listed; the first one says ${JSON.stringify(text)}`);
} else if (step === "link") {
	const [file] = args;
	const written = () => (existsSync(file) ? readFileSync(file, "utf8").split(/\r?\n/).filter(Boolean) : []);
	rmSync(file, { force: true });
	await inbox();
	const page = await run("return location.href;");
	await run(`[...document.querySelectorAll("[role=option]")].find((row) => row.innerText.includes("#lowmail-dev")).click();`);
	const link = `document.querySelector("iframe.lm-frame")?.contentDocument?.querySelector('a[href="https://slack.example/lowmail-dev"]')`;
	await until("The message with the link did not open", `return !!${link};`);
	await sleep(500); // the frame takes its height
	const { x, y } = await run(`
		const frame = document.querySelector("iframe.lm-frame").getBoundingClientRect(), a = ${link}.getBoundingClientRect();
		return { x: frame.left + a.left + a.width / 2, y: frame.top + a.top + a.height / 2 };`);
	for (const type of ["mousePressed", "mouseReleased"]) await send("Input.dispatchMouseEvent", { type, x, y, button: "left", clickCount: 1 });
	await sleep(2000);
	if (written().join() !== "https://slack.example/lowmail-dev") throw new Error(`The link opened ${JSON.stringify(written())}`);
	if ((await run("return location.href;")) !== page) throw new Error("The link left the app's page");
	console.log(`OK: the link opened ${written()} outside the window`);
} else if (step === "compose") {
	const subject = JSON.stringify(args[0]);
	await until("The mailto: link did not open the editor", `return document.querySelector("#lm-subject")?.value === ${subject};`);
	console.log(`OK: the editor opened with the subject ${subject}`);
} else {
	throw new Error(`Unknown step ${step}`);
}
ws.close();
