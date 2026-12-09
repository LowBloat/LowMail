/**
 * Browser tests of the webmail against `lowmail demo` (the web server with
 * its built-in test mail server), started fresh for every run with an empty
 * data folder (under <temp>/lowmail-e2e, see e2e/run-dir.ts).
 *
 *   bun run build
 *   bun run e2e
 *
 * e2e/server.ts builds this checkout's server with `--features demo` (cargo
 * only rebuilds what changed) and runs a copy of it from the run folder.
 *
 * Environment:
 *   E2E_PORT          web port (18480); E2E_IMAP_PORT, E2E_SMTP_PORT,
 *                     E2E_SIEVE_PORT the demo mail server (11143, 11025, 14190)
 *   E2E_DAV_PORT      the demo CalDAV/CardDAV server (15232)
 *   E2E_SERVER_BIN    run this `lowmail` binary (built with `--features demo`)
 *                     instead of building one
 *   E2E_CHANNEL       a browser installed on this machine instead of the
 *                     bundled Chromium, e.g. `msedge` or `chrome`
 *
 * The bundled Chromium runs as the full browser in its new headless mode,
 * not the lighter headless shell: the shell always reports notifications as
 * blocked, so the push settings could not be tested.
 */
import { defineConfig, devices } from "@playwright/test";
import { dataDir } from "./e2e/run-dir";

const port = process.env.E2E_PORT ?? "18480";
const baseURL = `http://127.0.0.1:${port}`;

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
			use: { ...devices["Desktop Chrome"], viewport: { width: 1400, height: 900 }, channel: process.env.E2E_CHANNEL || "chromium" },
		},
	],
	webServer: {
		command: "bun e2e/server.ts",
		url: `${baseURL}/healthz`,
		reuseExistingServer: false,
		// The server may have to be built first.
		timeout: 600_000,
		stdout: "ignore",
		stderr: "pipe",
		env: {
			LOWMAIL_LISTEN: `127.0.0.1:${port}`,
			LOWMAIL_DATA_DIR: dataDir,
			LOWMAIL_DEMO_IMAP_PORT: process.env.E2E_IMAP_PORT ?? "11143",
			LOWMAIL_DEMO_SMTP_PORT: process.env.E2E_SMTP_PORT ?? "11025",
			LOWMAIL_DEMO_SIEVE_PORT: process.env.E2E_SIEVE_PORT ?? "14190",
			LOWMAIL_DEMO_DAV_PORT: process.env.E2E_DAV_PORT ?? "15232",
			LOWMAIL_LOG: "warn",
			// e2e/ai.spec.ts points the AI assistant at a stub provider on this machine.
			LOWMAIL_AI_PRIVATE_URLS: "1",
			// The local copy of the mail and its index, per session (e2e/cache.spec.ts).
			LOWMAIL_CACHE: "session",
			// oauth: a stub provider on a free port, offered on the sign-in page (e2e/oauth.spec.ts).
			LOWMAIL_DEMO_OAUTH: "1",
		},
	},
});
