// Drives an installed LowMail on Windows through its WebView2 DevTools port,
// against the test mail server (cmd/lowmail-testserver).
//
//   bun packaging/test/windows-app.mjs <port> add-account <imap> <smtp> <sieve>
//       saves alice's account, whose servers listen on these ports, the way
//       the setup page of the Tauri builds did, and waits for her inbox
//   bun packaging/test/windows-app.mjs <port> inbox
//       waits for the inbox and opens its first message
//   bun packaging/test/windows-app.mjs <port> compose <subject>
//       waits for the editor a mailto: link opened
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
	await run(`document.querySelector("[role=option]").click();`);
	const text = await until("The message did not open", `return document.querySelector("iframe.lm-frame")?.contentDocument?.body?.innerText.trim().slice(0, 200);`);
	console.log(`OK: ${rows} messages listed; the first one says ${JSON.stringify(text)}`);
} else if (step === "compose") {
	const subject = JSON.stringify(args[0]);
	await until("The mailto: link did not open the editor", `return document.querySelector("#lm-subject")?.value === ${subject};`);
	console.log(`OK: the editor opened with the subject ${subject}`);
} else {
	throw new Error(`Unknown step ${step}`);
}
ws.close();
