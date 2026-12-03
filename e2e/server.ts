/**
 * Starts `lowmail demo` for the Playwright run (the config's webServer).
 *
 * Without E2E_SERVER_BIN it builds this checkout's server with the `demo`
 * feature (cargo only rebuilds what changed) and runs a copy of the binary
 * from the run folder: the target folder may be shared with other checkouts,
 * whose builds would overwrite the binary or (on Windows) fail on a running one.
 *
 * Folders of earlier runs are removed first: Playwright stops this server
 * after its global teardown, so on Windows the teardown cannot delete the
 * folder of the run that just ended.
 */
import { spawn, spawnSync } from "node:child_process";
import { copyFileSync, mkdirSync, readdirSync, rmSync } from "node:fs";
import { basename, dirname, join } from "node:path";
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

/** Builds the server with the demo feature and returns the binary cargo made. */
function buildServer(): string {
	const build = spawnSync("cargo", ["build", "-p", "lowmail-server", "--features", "demo", "--message-format=json-render-diagnostics"], {
		stdio: ["ignore", "pipe", "inherit"],
		encoding: "utf8",
		maxBuffer: 256 * 1024 * 1024,
	});
	if (build.error) throw build.error;
	if (build.status !== 0) throw new Error(`cargo build failed (exit ${build.status})`);
	let bin: string | undefined;
	for (const line of build.stdout.split("\n")) {
		if (!line.startsWith("{")) continue;
		const msg = JSON.parse(line) as { reason?: string; target?: { name?: string; kind?: string[] }; executable?: string | null };
		if (msg.reason === "compiler-artifact" && msg.target?.name === "lowmail" && msg.target.kind?.includes("bin") && msg.executable) {
			bin = msg.executable;
		}
	}
	if (!bin) throw new Error("cargo did not report the lowmail binary");
	return bin;
}

// The config hands over `<run folder>/data`.
const runDir = dirname(process.env.LOWMAIL_DATA_DIR ?? "");
if (dirname(runDir) !== runsRoot) throw new Error(`LOWMAIL_DATA_DIR must lie in a run folder under ${runsRoot}: start the suite with \`bun run e2e\``);

removeEarlierRuns(runDir);
mkdirSync(runDir, { recursive: true });

let bin = process.env.E2E_SERVER_BIN;
if (!bin) {
	const built = buildServer();
	bin = join(runDir, basename(built));
	copyFileSync(built, bin);
}

const server = spawn(bin, ["demo"], { stdio: "inherit" });
server.on("error", (e) => {
	console.error(`could not start ${bin}: ${e.message}`);
	process.exit(1);
});
server.on("exit", (code, signal) => process.exit(code ?? (signal ? 1 : 0)));
for (const signal of ["SIGINT", "SIGTERM"] as const) {
	process.on(signal, () => server.kill(signal));
}
