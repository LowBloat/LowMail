// Usage: bun scripts/check-version.mjs [vX.Y.Z]
// The version lives in package.json (the programs embed it, the packaging
// scripts read it). Fails when it is not X.Y.Z or differs from the given tag.
import { appendFileSync, readFileSync } from "node:fs";

const version = String(JSON.parse(readFileSync(new URL("../package.json", import.meta.url), "utf8")).version);
console.log(version);

// The Windows setup and the release tags need a plain X.Y.Z.
if (!/^\d+\.\d+\.\d+$/.test(version)) {
	console.error(`package.json version ${version} is not X.Y.Z.`);
	process.exit(1);
}

const tag = process.argv[2];
if (tag && tag !== `v${version}`) {
	console.error(`Tag ${tag} does not match version ${version}.`);
	process.exit(1);
}

if (process.env.GITHUB_OUTPUT) appendFileSync(process.env.GITHUB_OUTPUT, `version=${version}\n`);
