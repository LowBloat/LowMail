import { randomBytes } from "node:crypto";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

/** Every run gets a folder of its own under this one (server binary and data). */
export const runsRoot = join(tmpdir(), "lowmail-e2e");

/**
 * The folder of this run. Only a name: nothing is created when the config is
 * loaded (`playwright test --list`, editor plugins); e2e/server.ts creates it.
 * The config is loaded again in every worker, which inherit the environment:
 * `LOWMAIL_E2E_RUN_DIR` is set here and only taken back when it lies under
 * `runsRoot`, so the teardown never deletes a folder of anyone else's.
 */
function pick(): string {
	const inherited = process.env.LOWMAIL_E2E_RUN_DIR;
	if (inherited && dirname(inherited) === runsRoot) return inherited;
	const dir = join(runsRoot, `${Date.now().toString(36)}-${randomBytes(4).toString("hex")}`);
	process.env.LOWMAIL_E2E_RUN_DIR = dir;
	return dir;
}

export const runDir = pick();
export const dataDir = join(runDir, "data");
