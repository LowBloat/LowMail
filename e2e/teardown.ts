import { rm } from "node:fs/promises";

/** Removes the run's data folder. The server may still hold the database
 * open (Windows refuses to delete it then): the system's temp cleanup gets it. */
export default async function teardown() {
	const dir = process.env.LOWMAIL_E2E_DATA_DIR;
	if (!dir) return;
	await rm(dir, { recursive: true, force: true, maxRetries: 3, retryDelay: 200 }).catch(() => {});
}
