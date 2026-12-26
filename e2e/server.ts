/**
 * Starts `lowmail demo` for the Playwright run (the config's webServer).
 *
 * Without E2E_SERVER_BIN it builds this checkout's server with the `demo` tag
 * (Go only rebuilds what changed) into the run folder.
 *
 * Folders of earlier runs are removed first: Playwright stops this server
 * after its global teardown, so on Windows the teardown cannot delete the
 * folder of the run that just ended.
 */
import { spawn, spawnSync } from "node:child_process";
import { mkdirSync, readdirSync, rmSync } from "node:fs";
import { dirname, join } from "node:path";
import { runsRoot } from "./run-dir";

function removeEarlierRuns(current: string) {
	let entries: string[] = [];
	try {
		entries = readdirSync(runsRoot);
	} catch {
		return;
	}
	for (const name of entries) {
		const dir = join(runsRoot, name);
		if (dir === current) continue;
		try {
			rmSync(dir, { recursive: true, force: true });
		} catch {
			// Still in use: the next run tries again.
		}
	}
}

/** Builds the server with the demo mail server into the run folder. */
function buildServer(dir: string): string {
	const bin = join(dir, process.platform === "win32" ? "lowmail.exe" : "lowmail");
	const build = spawnSync("go", ["build", "-tags", "demo", "-o", bin, "./cmd/lowmail"], {
		stdio: "inherit",
		env: { ...process.env, CGO_ENABLED: "0" },
	});
	if (build.error) throw build.error;
	if (build.status !== 0) throw new Error(`go build failed (exit ${build.status})`);
	return bin;
}

// The config hands over `<run folder>/data`.
const runDir = dirname(process.env.LOWMAIL_DATA_DIR ?? "");
if (dirname(runDir) !== runsRoot) throw new Error(`LOWMAIL_DATA_DIR must lie in a run folder under ${runsRoot}: start the suite with \`bun run e2e\``);

removeEarlierRuns(runDir);
mkdirSync(runDir, { recursive: true });

const bin = process.env.E2E_SERVER_BIN || buildServer(runDir);

const server = spawn(bin, ["demo"], { stdio: "inherit" });
server.on("error", (e) => {
	console.error(`could not start ${bin}: ${e.message}`);
	process.exit(1);
});
server.on("exit", (code, signal) => process.exit(code ?? (signal ? 1 : 0)));
for (const signal of ["SIGINT", "SIGTERM"] as const) {
	process.on(signal, () => server.kill(signal));
}
