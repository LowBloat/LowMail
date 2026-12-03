import { rm } from "node:fs/promises";
import { runDir } from "./run-dir";

/** Removes the run's folder. Playwright stops the server only after this, so
 * on Windows (open files can't be deleted) the next run removes it instead. */
export default async function teardown() {
	await rm(runDir, { recursive: true, force: true }).catch(() => {});
}
