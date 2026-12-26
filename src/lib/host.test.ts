import { describe, expect, test } from "bun:test";
import { backendError, isDesktop, isMobile, isMobileAgent, isNativePage, osOf } from "./host";

describe("the native app", () => {
	const page = (url: string) => {
		const { hostname, protocol } = new URL(url);
		return isNativePage({ hostname, protocol });
	};

	test("runs on the addresses Wails serves", () => {
		expect(page("http://wails.localhost/")).toBe(true);
		expect(page("https://wails.localhost/")).toBe(true);
		expect(page("http://wails.localhost:9245/")).toBe(true);
		expect(page("wails://localhost/")).toBe(true);
	});

	test("is not the webmail", () => {
		expect(page("https://mail.example.com/webmail/")).toBe(false);
		expect(page("http://localhost:8480/")).toBe(false);
		expect(page("http://127.0.0.1:1430/")).toBe(false);
		expect(page("https://wails.localhost.example.com/")).toBe(false);
		expect(isNativePage(undefined)).toBe(false);
	});

	test("nor the tests", () => {
		expect(isDesktop).toBe(false);
		expect(isMobile).toBe(false);
	});

	test("is mobile on Android and iOS only", () => {
		expect(isMobileAgent("Mozilla/5.0 (Linux; Android 15; Pixel 8; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/140.0 Mobile Safari/537.36")).toBe(true);
		expect(isMobileAgent("Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko)")).toBe(true);
		expect(isMobileAgent("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36 Edg/140.0")).toBe(false);
		expect(isMobileAgent("Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15")).toBe(false);
	});
});

test("the system behind the window", () => {
	expect(osOf("Win32")).toBe("windows");
	expect(osOf("MacIntel")).toBe("macos");
	expect(osOf("Linux x86_64")).toBe("linux");
});

describe("backendError", () => {
	const auth = { kind: "auth", message: "Wrong password.", detail: "NO [AUTHENTICATIONFAILED]", code: "oauthRevoked" };

	test("takes the error object from the cause", () => {
		expect(backendError(new Error("Wrong password.", { cause: auth }))).toEqual(auth);
	});

	test("reads it from the text where the bridge has no cause", () => {
		expect(backendError(new Error(JSON.stringify(auth)))).toEqual(auth);
		expect(backendError(new Error(`invoke: ${JSON.stringify(auth)}`))).toEqual(auth);
	});

	test("reports anything else as an internal error", () => {
		expect(backendError(new Error("unknown bound method"))).toEqual({ kind: "internal", message: "unknown bound method" });
		expect(backendError(new Error("bad {input}"))).toEqual({ kind: "internal", message: "bad {input}" });
		expect(backendError("gone")).toEqual({ kind: "internal", message: "gone" });
		expect(backendError(new TypeError("x", { cause: { name: "y" } }))).toEqual({ kind: "internal", message: "x" });
	});
});
