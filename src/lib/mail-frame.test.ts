import { describe, expect, test } from "bun:test";
import { frameShell } from "./editor/frame";
import { frameHead, frameSandbox } from "./mail-frame";

const UA = {
	edge: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 Edg/140.0.0.0",
	android: "Mozilla/5.0 (Linux; Android 15; Pixel 8; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/140.0.0.0 Mobile Safari/537.36",
	firefox: "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0",
	safari: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Safari/605.1.15",
	wkwebview: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko)",
	webkitgtk: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15",
	chromeOnIos: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/140.0 Mobile/15E148 Safari/604.1",
};

describe("frameSandbox", () => {
	test("lets WebKit call the page's listeners", () => {
		for (const ua of [UA.safari, UA.wkwebview, UA.webkitgtk, UA.chromeOnIos]) expect(frameSandbox(ua)).toBe("allow-same-origin allow-scripts");
	});

	test("allows no scripts where they are not needed", () => {
		for (const ua of [UA.edge, UA.android, UA.firefox]) expect(frameSandbox(ua)).toBe("allow-same-origin");
	});
});

describe("the policy of mail frames", () => {
	const policyOf = (html: string) => /^<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="([^"]*)">/.exec(html)?.[1];

	for (const [name, html] of [
		["a message", frameHead("img-src data: https:; style-src 'unsafe-inline'")],
		["the editor", frameShell()],
	]) {
		test(`${name}: comes first and lets nothing run`, () => {
			const policy = policyOf(html);
			expect(policy).toBeDefined();
			const directives = new Map(policy!.split(";").map((d) => d.trim().split(/\s+/)).map(([name, ...values]) => [name, values.join(" ")]));
			expect(directives.get("default-src")).toBe("'none'");
			for (const name of ["script-src", "object-src", "frame-src", "base-uri", "form-action"]) expect(directives.get(name)).toBe("'none'");
			for (const name of ["script-src-elem", "script-src-attr", "worker-src", "connect-src"]) expect(directives.has(name)).toBe(false);
		});
	}
});
