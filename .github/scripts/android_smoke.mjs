// Drives LowMail on the Android emulator, through the DevTools port of its
// WebView (`adb forward tcp:9222`), against the test mail server on the host,
// which the emulator sees at 10.0.2.2. android_smoke.sh runs the steps.
//
//   bun android_smoke.mjs seed <lowmail.db>   puts an account in a database
//   bun android_smoke.mjs add-account         adds it as the interface does
//   bun android_smoke.mjs inbox               waits for the inbox, opens a message
//   bun android_smoke.mjs save                saves a file with Android's dialog
import { Database } from "bun:sqlite";
import { execFileSync } from "node:child_process";

const [step, ...args] = process.argv.slice(2);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const host = (port) => ({ host: "10.0.2.2", port, security: "none", acceptInvalidCerts: false });
const account = {
	id: "",
	label: "",
	name: "Alice",
	email: "alice@lowmail.test",
	username: "alice@lowmail.test",
	imap: host(1143),
	smtp: host(1025),
	sieve: host(4190),
	smtpAuth: true,
};

if (step === "seed") {
	const db = new Database(args[0], { readwrite: true, create: false });
	const id = "0a1b2c3d-0000-4000-8000-000000000001";
	db.run("INSERT INTO accounts (id, position, data) VALUES (?, 0, ?)", [id, JSON.stringify({ ...account, id })]);
	db.run("PRAGMA wal_checkpoint(TRUNCATE)");
	db.close();
	console.log(id);
	process.exit(0);
}

async function connect() {
	for (let i = 0; i < 60; i++) {
		const pages = await fetch("http://127.0.0.1:9222/json")
			.then((r) => r.json())
			.catch(() => []);
		const page = pages.find((p) => p.type === "page" && p.webSocketDebuggerUrl && p.url.startsWith("https://wails.localhost/"));
		if (page) {
			const ws = new WebSocket(page.webSocketDebuggerUrl);
			await new Promise((resolve, reject) => ((ws.onopen = resolve), (ws.onerror = reject)));
			return ws;
		}
		await sleep(1000);
	}
	throw new Error("No page of LowMail to debug");
}

const ws = await connect();
let seq = 0;
const pending = new Map();
ws.onmessage = (m) => {
	const msg = JSON.parse(m.data);
	pending.get(msg.id)?.(msg);
	pending.delete(msg.id);
};

async function run(code) {
	const id = ++seq;
	const params = { expression: `(async () => { ${code} })()`, awaitPromise: true, returnByValue: true };
	const r = await new Promise((resolve) => {
		pending.set(id, resolve);
		ws.send(JSON.stringify({ id, method: "Runtime.evaluate", params }));
	});
	if (r.error || r.result?.exceptionDetails) throw new Error(JSON.stringify(r.error ?? r.result.exceptionDetails).slice(0, 800));
	return r.result?.result?.value;
}

/** Evaluates `code` until it returns something, or fails with what the page shows. */
async function until(what, code) {
	for (let i = 0; i < 60; i++) {
		const value = await run(code).catch(() => undefined);
		if (value) return value;
		await sleep(1500);
	}
	const text = await run("return document.body.innerText.slice(0, 1000);").catch((e) => String(e));
	throw new Error(`${what}. The page shows:\n${text}`);
}

/**
 * An expression that calls a command of the Go side the way the page's Wails
 * runtime does on Android: window.wails (PageBridge.java) takes the call, and
 * the answer comes to window._wailsAndroidCallback, which the runtime owns.
 */
function invoke(command, args) {
	const call = {
		object: 0,
		method: 0,
		windowName: "",
		args: { methodName: "github.com/LowBloat/LowMail/internal/desktop.Service.Invoke", args: [command, args] },
		clientId: "smoke",
	};
	return `new Promise((resolve, reject) => {
		const id = "smoke-" + Math.random().toString(36).slice(2);
		const call = ${JSON.stringify(call)};
		call.args["call-id"] = id;
		const runtime = window._wailsAndroidCallback;
		window._wailsAndroidCallback = (to, response, error) => {
			if (to !== id) return runtime?.(to, response, error);
			window._wailsAndroidCallback = runtime;
			const answer = error ? { ok: false, error } : JSON.parse(response);
			if (answer.ok) resolve(answer.data ?? answer.text);
			else reject(new Error(answer.error));
		};
		window.wails.invokeAsync(id, JSON.stringify(call));
	})`;
}

const adb = (...command) => execFileSync("adb", command, { encoding: "utf8" });

/** Taps the button of a screen that is Android's, not the page's. */
async function tap(id) {
	for (let i = 0; i < 30; i++) {
		await sleep(1000);
		let screen = "";
		try {
			screen = adb("exec-out", "uiautomator", "dump", "/dev/tty");
		} catch {} // while the screen moves there is nothing to dump
		const node = screen.match(/<node [^>]*>/g)?.find((n) => n.includes(`resource-id="${id}"`));
		const bounds = node?.match(/bounds="\[(\d+),(\d+)\]\[(\d+),(\d+)\]"/);
		if (bounds) {
			const [left, top, right, bottom] = bounds.slice(1).map(Number);
			adb("shell", "input", "tap", String((left + right) >> 1), String((top + bottom) >> 1));
			return;
		}
	}
	throw new Error(`Android showed no ${id}`);
}

await until("The page did not start", `return typeof window.wails?.invokeAsync === "function" && document.body.innerText.trim() !== "";`);

const inbox = () => until("The inbox did not load", `return document.querySelectorAll("[role=option]").length;`);

if (step === "add-account") {
	const save = { account, password: "alice" };
	await run(`await ${invoke("account_test", save)}; await ${invoke("account_save", save)};`);
	await run("location.reload();").catch(() => {});
	console.log(`OK: account saved, ${await inbox()} messages listed`);
} else if (step === "inbox") {
	const rows = await inbox();
	await run(`document.querySelector("[role=option]").click();`);
	const text = await until("The message did not open", `return document.querySelector("iframe.lm-frame")?.contentDocument?.body?.innerText.trim().slice(0, 200);`);
	console.log(`OK: ${rows} messages listed; the first one says ${JSON.stringify(text)}`);
} else if (step === "save") {
	const text = "Olá from LowMail \u{1F4EC}\n"; // letters of two and four bytes
	const name = `lowmail-smoke-${Date.now()}.txt`;
	await run(`window.smokeSaved = undefined;
		void ${invoke("text_save", { filename: name, text })}.then((saved) => (window.smokeSaved = { saved }), (e) => (window.smokeSaved = { error: String(e) }));`);
	await tap("android:id/button1");
	const answer = await until("The file was not saved", "return window.smokeSaved;");
	if (answer.saved !== true) throw new Error(`The file was not saved: ${JSON.stringify(answer)}`);
	const path = adb("shell", `find /sdcard/ -name ${name} 2>/dev/null; true`).trim();
	const written = path && adb("exec-out", "cat", path);
	if (written !== text) throw new Error(`The saved file (${path || "not found"}) says ${JSON.stringify(written)}`);
	console.log(`OK: saved ${path}`);
} else {
	throw new Error(`Unknown step ${step}`);
}
ws.close();
