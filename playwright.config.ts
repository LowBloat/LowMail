/**
 * Browser tests of the webmail against `lowmail demo` (the web server with
 * its built-in test mail server), started fresh for every run with an empty
 * data folder.
 *
 *   bun run build && cargo build -p lowmail-server --features demo
 *   bun run e2e
 *
 * Environment:
 *   E2E_PORT          web port (18480); E2E_IMAP_PORT, E2E_SMTP_PORT,
 *                     E2E_SIEVE_PORT the demo mail server (11143, 11025, 14190)
 *   E2E_SERVER_BIN    the `lowmail` binary (target/debug/lowmail, or under
 *                     CARGO_TARGET_DIR, built with `--features demo`; without
 *                     it the suite uses `cargo run`)
 *   E2E_CHANNEL       a browser installed on this machine instead of the
 *                     bundled Chromium, e.g. `msedge` or `chrome`
 */
import { existsSync, mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { defineConfig, devices } from "@playwright/test";

const port = process.env.E2E_PORT ?? "18480";
const baseURL = `http://127.0.0.1:${port}`;

// The config is loaded again in every worker: reuse the folder made by the
// first load (workers inherit the environment) instead of making new ones.
const dataDir = (process.env.LOWMAIL_E2E_DATA_DIR ??= mkdtempSync(join(tmpdir(), "lowmail-e2e-")));

function serverCommand(): string {
	const exe = process.platform === "win32" ? "lowmail.exe" : "lowmail";
	const bin = process.env.E2E_SERVER_BIN ?? resolve(process.env.CARGO_TARGET_DIR ?? "target", "debug", exe);
	return existsSync(bin) ? `"${bin}" demo` : "cargo run -p lowmail-server --features demo -- demo";
}

export default defineConfig({
	testDir: "e2e",
	// One mail server for the whole run: tests run one at a time.
	fullyParallel: false,
	workers: 1,
	forbidOnly: !!process.env.CI,
	// Tests change the shared mailboxes, so a retry would not start from the same state.
	retries: 0,
	// Generous: a test signs in one or two accounts and sends mail through SMTP and IMAP.
	timeout: 120_000,
	expect: { timeout: 10_000 },
	reporter: [["list"], ["html", { open: "never" }]],
	globalTeardown: "./e2e/teardown.ts",
	use: {
		baseURL,
		locale: "en-US",
		timezoneId: "America/Sao_Paulo",
		trace: "retain-on-failure",
		screenshot: "only-on-failure",
	},
	projects: [
		{
			name: "chromium",
			use: { ...devices["Desktop Chrome"], viewport: { width: 1400, height: 900 }, channel: process.env.E2E_CHANNEL || undefined },
		},
	],
	webServer: {
		command: serverCommand(),
		url: `${baseURL}/healthz`,
		reuseExistingServer: false,
		// `cargo run` may have to build the server first.
		timeout: 600_000,
		stdout: "ignore",
		stderr: "pipe",
		env: {
			LOWMAIL_LISTEN: `127.0.0.1:${port}`,
			LOWMAIL_DATA_DIR: dataDir,
			LOWMAIL_DEMO_IMAP_PORT: process.env.E2E_IMAP_PORT ?? "11143",
			LOWMAIL_DEMO_SMTP_PORT: process.env.E2E_SMTP_PORT ?? "11025",
			LOWMAIL_DEMO_SIEVE_PORT: process.env.E2E_SIEVE_PORT ?? "14190",
			LOWMAIL_LOG: "warn",
		},
	},
});
