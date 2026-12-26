// Runs the desktop app in development: the Vite dev server for the interface
// (hot reload) and the Go backend, which proxies the interface from Vite.
// Restart it after changing Go code; `go run` rebuilds in seconds.
//
//   bun run app
//
// It opens the same accounts as an installed LowMail: set LOWMAIL_DATA_DIR and
// LOWMAIL_KEYRING_SERVICE to keep a test copy apart.
import { spawn } from "node:child_process";

const VITE_URL = "http://127.0.0.1:1430";

const children = [];
const stop = (code = 0) => {
	for (const child of children) child.kill();
	process.exit(code);
};
process.on("SIGINT", () => stop(0));

const vite = spawn("bun", ["x", "vite"], { stdio: "inherit", shell: process.platform === "win32" });
children.push(vite);

async function viteReady() {
	for (let i = 0; i < 300; i++) {
		try {
			if ((await fetch(VITE_URL)).ok) return;
		} catch {
			// Not listening yet.
		}
		await new Promise((r) => setTimeout(r, 200));
	}
	throw new Error(`Vite did not start at ${VITE_URL}`);
}

await viteReady();
// On Linux, WebKitGTK 4.1 as in the packages (Wails' default is 6.0).
const tags = process.platform === "linux" ? ["-tags", "gtk3"] : [];
const app = spawn("go", ["run", ...tags, "."], {
	stdio: "inherit",
	env: { ...process.env, FRONTEND_DEVSERVER_URL: VITE_URL },
});
children.push(app);
app.on("exit", (code) => stop(code ?? 0));
vite.on("exit", (code) => stop(code ?? 1));
