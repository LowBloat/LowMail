import { createHash } from "node:crypto";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import { caThemePlugin } from "@codeatlasdev/ui/vite";
import { defineConfig, transformWithOxc, type Plugin } from "vite";
import { version } from "./package.json";
import { theme } from "./src/theme.ts";

/** Where the mail server's API is in development (`bun run server`). */
const api = `http://127.0.0.1:${process.env.LOWMAIL_DEV_API_PORT ?? 8480}`;

/** Tells the Go programs, which embed the build, the version they are. */
function versionFile(): Plugin {
	return {
		name: "lowmail-version",
		apply: "build",
		generateBundle() {
			this.emitFile({ type: "asset", fileName: "version.json", source: JSON.stringify({ version }) });
		},
	};
}

/** Files of the app shell the service worker keeps (no source maps). */
const SHELL_FILE = /\.(js|css|woff2?|svg|png|webmanifest)$/;

function filesIn(dir: string): string[] {
	try {
		return readdirSync(dir, { recursive: true, withFileTypes: true })
			.filter((e) => e.isFile())
			.map((e) => relative(dir, join(e.parentPath, e.name)).split(sep).join("/"));
	} catch {
		return [];
	}
}

/**
 * Writes `sw.js` (from src/sw/service-worker.ts) next to index.html, with
 * the list of shell files and a version made from their contents, so every
 * build that changes anything installs as a new service worker.
 */
function serviceWorker(): Plugin {
	let publicDir = "";
	let root = "";
	return {
		name: "lowmail-sw",
		apply: "build",
		enforce: "post",
		configResolved(config) {
			publicDir = config.publicDir;
			root = config.root;
		},
		async generateBundle(_options, bundle) {
			if (!bundle["index.html"]) throw new Error("lowmail-sw: index.html is not in the bundle yet");
			const hash = createHash("sha256");
			const shell = ["./"];
			for (const name of Object.keys(bundle).sort()) {
				const item = bundle[name];
				hash.update(name);
				hash.update(item.type === "chunk" ? item.code : item.source);
				// The native app's bridge is never used in a browser.
				const native = item.type === "chunk" && item.moduleIds.some((id) => id.includes("@wailsio/runtime"));
				if (SHELL_FILE.test(name) && !native) shell.push(name);
			}
			for (const name of filesIn(publicDir).sort()) {
				hash.update(name);
				hash.update(readFileSync(join(publicDir, name)));
				if (SHELL_FILE.test(name)) shell.push(name);
			}
			const version = hash.digest("hex").slice(0, 16);
			const source = readFileSync(join(root, "src/sw/service-worker.ts"), "utf8");
			const { code } = await transformWithOxc(source, "service-worker.ts", { lang: "ts" });
			const out = code.replaceAll("__LOWMAIL_VERSION__", JSON.stringify(version)).replaceAll("__LOWMAIL_SHELL__", JSON.stringify(shell));
			this.emitFile({ type: "asset", fileName: "sw.js", source: out });
		},
	};
}

// One build serves both front ends, the desktop app and the web server
// (`lowmail`), which embed it. Relative asset paths let the web app live under
// any path behind a reverse proxy (/webmail/, for example).
export default defineConfig({
	base: "./",
	plugins: [caThemePlugin(theme), svelte(), versionFile(), serviceWorker()],
	clearScreen: false,
	server: {
		port: 1430,
		strictPort: true,
		host: "127.0.0.1",
		watch: { ignored: ["**/build/**", "**/bin/**", "**/target/**", "**/*.go"] },
		// Only the web app asks for it: the desktop app has no /api.
		proxy: { "/api": { target: api, changeOrigin: false } },
	},
	build: {
		outDir: "internal/webui/dist",
		emptyOutDir: true,
		target: "es2022",
		chunkSizeWarningLimit: 1500,
	},
});
