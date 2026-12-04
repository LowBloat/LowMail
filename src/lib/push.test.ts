import { describe, expect, test } from "bun:test";
import { base64UrlToBytes, bytesToBase64Url, openTarget, parseOpenHash, pushBlocker, sameKey } from "./push";

describe("keys", () => {
	// A VAPID public key: 65 bytes, uncompressed point (0x04 first).
	const key = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8";

	test("base64url round trip", () => {
		const bytes = base64UrlToBytes(key);
		expect(bytes.length).toBe(65);
		expect(bytes[0]).toBe(4);
		expect(bytesToBase64Url(bytes)).toBe(key);
		expect(bytesToBase64Url(bytes.buffer)).toBe(key);
		expect(bytesToBase64Url(new Uint8Array([251, 255]))).toBe("-_8");
	});

	test("a subscription made with another server key does not match", () => {
		expect(sameKey(base64UrlToBytes(key).buffer, key)).toBe(true);
		expect(sameKey(base64UrlToBytes(key).buffer, key + "=")).toBe(true);
		expect(sameKey(new Uint8Array(65).buffer, key)).toBe(false);
		expect(sameKey(null, key)).toBe(false);
	});
});

describe("opening a notification's message", () => {
	test("from the address a new tab opens", () => {
		const hash = "#open?" + new URLSearchParams({ account: "ana@x.com", folder: "INBOX/Notas fiscais", uid: "42" }).toString();
		expect(parseOpenHash(hash)).toEqual({ account: "ana@x.com", folder: "INBOX/Notas fiscais", uid: 42 });
		expect(parseOpenHash("#something")).toBeNull();
		expect(parseOpenHash("")).toBeNull();
		expect(parseOpenHash("#open?folder=INBOX&uid=abc")).toBeNull();
		expect(parseOpenHash("#open?folder=&uid=3")).toBeNull();
	});

	test("from a service worker message", () => {
		expect(openTarget({ type: "lowmail:open", folder: "INBOX", uid: 7 })).toEqual({ account: "", folder: "INBOX", uid: 7 });
		expect(openTarget({ folder: "INBOX", uid: -1 })).toBeNull();
		expect(openTarget({ folder: 3, uid: 1 })).toBeNull();
		expect(openTarget(null)).toBeNull();
	});

	// unified-followup
	test("a follow-up reminder", () => {
		const id = "0f8c1d2e-3b4a-4c5d-8e9f-a0b1c2d3e4f5";
		expect(openTarget({ followUp: id, folder: "Sent", uid: 4, account: "a@x" })).toEqual({ account: "a@x", folder: "", uid: 0, followUp: id });
		expect(parseOpenHash(`#open?account=a%40x&followUp=${id}`)).toEqual({ account: "a@x", folder: "", uid: 0, followUp: id });
		expect(openTarget({ followUp: "../x" })).toBeNull();
		expect(openTarget({ followUp: "../x", folder: "INBOX", uid: 2 })).toEqual({ account: "", folder: "INBOX", uid: 2 });
	});
});

test("why push cannot be turned on", () => {
	const ok = { desktop: false, serverPush: true, secure: true, serviceWorker: true, pushManager: true, notifications: true };
	expect(pushBlocker(ok)).toBeNull();
	expect(pushBlocker({ ...ok, desktop: true })).toBe("desktop");
	expect(pushBlocker({ ...ok, serverPush: false })).toBe("server");
	expect(pushBlocker({ ...ok, secure: false })).toBe("insecure");
	expect(pushBlocker({ ...ok, pushManager: false })).toBe("browser");
});
