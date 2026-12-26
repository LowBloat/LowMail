/**
 * What links do, decided from their address alone: web, phone and SMS
 * addresses leave the app, e-mail addresses open the composer, anything else
 * is refused. Messages are written by strangers, so an address is read the
 * way browsers read it (WHATWG URL) and never guessed into something it does
 * not say.
 */

const LINK_SCHEMES = /^(https?:|mailto:|tel:|sms:)/i;

/** Links a message may carry: web, e-mail, phone and in-page anchors. */
export function isSafeLink(href: string | null | undefined): boolean {
	const h = (href ?? "").trim();
	return LINK_SCHEMES.test(h) || h.startsWith("#");
}

/** The address typed in the link dialog as a link target, or null when it
 * cannot be one (spaces, other schemes such as `javascript:`). */
export function normalizeLink(input: string): string | null {
	const url = input.trim();
	if (!url || /\s/.test(url)) return null;
	if (LINK_SCHEMES.test(url)) return url;
	if (/^[a-z][a-z0-9+.-]*:/i.test(url) && !/^[^:/@]+:\d/.test(url)) return null;
	if (/^[^@/]+@[^@/]+\.[^@/]+$/.test(url)) return `mailto:${url}`;
	return `https://${url}`;
}

export type LinkRoute =
	/** A place in the same message. */
	| { kind: "anchor"; id: string }
	/** An e-mail address, for the composer. */
	| { kind: "mail"; url: string }
	/** An address for the system's browser or phone app. */
	| { kind: "open"; url: string }
	/** Nothing LowMail opens: the user is told, with the address. */
	| { kind: "refused"; url: string };

/** `www.example.com/x`, `example.com:8080` or `ana@example.com`. */
const STARTS_WITH_HOST = /^[^\s:/\\?#]+\.[^\s:/\\?#]+(:\d+)?([/?#]|$)/;

export function routeLink(href: string): LinkRoute | null {
	// Browsers drop line breaks inside an address and spaces around it.
	const address = href.replace(/[\t\n\r]/g, "").replace(/^[\0- ]+|[\0- ]+$/g, "");
	if (!address) return null;
	if (address.startsWith("#")) return { kind: "anchor", id: address.slice(1) };
	let url = address;
	if (/^[/\\]{2}/.test(address)) url = `https:${address}`;
	else if (STARTS_WITH_HOST.test(address)) url = normalizeLink(address) ?? address;
	if (/^mailto:/i.test(url)) return { kind: "mail", url };
	if (/^(tel|sms):./i.test(url)) return { kind: "open", url };
	return /^https?:/i.test(url) && hostOf(url) ? { kind: "open", url } : { kind: "refused", url: address };
}

/** The host a link opens, as the browser reads it (punycode shown as is). */
export function hostOf(url: string): string | null {
	try {
		return new URL(url).hostname || null;
	} catch {
		return null;
	}
}

/** What the app does with a link; `followLink` picks one of them. */
export interface LinkActions {
	anchor(id: string): unknown;
	mail(url: string): unknown;
	/** The text of the link shows the host `shown`, but it opens `actual`. */
	confirm(shown: string, actual: string): Promise<boolean>;
	open(url: string): unknown;
	refused(url: string): unknown;
}

/** Follows a link. `shownHost` is set when the engine found that its text
 * shows another site (`data-lm-link-host`): the user is asked first. */
export async function followLink(href: string, shownHost: string | null, actions: LinkActions): Promise<void> {
	const route = routeLink(href);
	if (!route) return;
	if (route.kind === "anchor") actions.anchor(route.id);
	else if (route.kind === "mail") await actions.mail(route.url);
	else if (route.kind === "refused") actions.refused(route.url);
	else if (!shownHost || (await actions.confirm(shownHost, hostOf(route.url) ?? route.url))) await actions.open(route.url);
}

/** The link under a click that opens links (left or middle button, with any
 * modifier), in the page or in a frame of it. */
export function clickedLink(e: MouseEvent): Element | null {
	// The right button's click opens the context menu.
	if (e.button > 1) return null;
	const node = e.target as Node | null;
	const element = node?.nodeType === 1 ? (node as Element) : (node?.parentElement ?? null);
	return element?.closest("a[href]") ?? null;
}

export interface TextPart {
	text: string;
	/** Set on the parts that are links. */
	href?: string;
}

/** Longer texts are shown as they are. The search takes the square of the
 * length: minutes, with the window frozen, for the place of an invitation
 * that is a few hundred thousand letters without a space. */
const LINKS_MAX = 20_000;

/** Splits plain text into words and the web and e-mail addresses in it. */
export function splitLinks(text: string): TextPart[] {
	if (text.length > LINKS_MAX) return [{ text }];
	const parts: TextPart[] = [];
	let last = 0;
	for (const m of text.matchAll(/(?:https?:\/\/|\bwww\.)[^\s<>"]+|[^\s<>"@:;,()[\]]+@[^\s<>"@:;,()[\]]+\.[a-z]{2,}/gi)) {
		// What ends the sentence is not part of the address, nor is a bracket
		// opened before it.
		let found = m[0].replace(/[.,;:!?'*_]+$/, "");
		while (/[)\]]$/.test(found) && !/[([]/.test(found)) found = found.slice(0, -1).replace(/[.,;:!?'*_]+$/, "");
		const route = routeLink(found);
		if (route?.kind !== "open" && route?.kind !== "mail") continue;
		if (m.index > last) parts.push({ text: text.slice(last, m.index) });
		parts.push({ text: found, href: route.url });
		last = m.index + found.length;
	}
	if (last < text.length) parts.push({ text: text.slice(last) });
	return parts;
}
