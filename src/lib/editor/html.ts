/**
 * HTML in and out of the compose editor.
 *
 * The editor's schema keeps what LowMail writes (paragraphs, headings,
 * lists, quotes, links, inline images, colour, size, alignment, indent).
 * Mail it did not write (the quoted original of a reply, a forwarded
 * message, an old draft or signature with tables and fonts) would lose its
 * look if forced through that schema, so `prepareForEditor` keeps such parts
 * whole: each run of top-level content the schema cannot hold is wrapped in
 * a `data-lm-raw` block that the editor shows and edits as it is, and
 * `finishForMail` unwraps it again. Everything here parses into inert
 * documents (DOMParser), so nothing loads or runs while it is read.
 */

export const RAW_ATTR = "data-lm-raw";
export const SIGNATURE_CLASS = "lm-signature";
/** Blocks written by `compose::prepare` around quoted and forwarded mail. */
export const MARKER_CLASSES = ["lm-quote-header", "lm-forward"] as const;

/** Text sizes of the toolbar, as recipients' clients understand them. */
export const FONT_SIZES = { small: "13px", large: "24px", huge: "32px" } as const;
/** `<font size>` of older drafts and signatures, as CSS sizes. */
const LEGACY_FONT_SIZES: Record<string, string> = { "1": "10px", "2": "13px", "4": "18px", "5": "24px", "6": "32px", "7": "48px" };
/** How a quote looks to recipients, as `compose::prepare` writes quoted mail
 * (most mail readers draw a bare `<blockquote>` as indented text only),
 * written as the editor writes styles, so a reopened draft keeps it as is. */
export const QUOTE_STYLE = "margin: 0 0 0 .8ex; border-left: 2px solid #a9b1a5; padding-left: 1ex";
export const INDENT_PX = 40;
export const MAX_INDENT = 8;

const INLINE_TAGS = new Set([
	"A",
	"ABBR",
	"B",
	"BDI",
	"BDO",
	"BIG",
	"BR",
	"CITE",
	"CODE",
	"DEL",
	"DFN",
	"EM",
	"FONT",
	"I",
	"IMG",
	"INS",
	"KBD",
	"MARK",
	"Q",
	"S",
	"SAMP",
	"SMALL",
	"SPAN",
	"STRIKE",
	"STRONG",
	"SUB",
	"SUP",
	"TIME",
	"TT",
	"U",
	"VAR",
	"WBR",
]);
const MARK_TAGS = new Set(["B", "STRONG", "I", "EM", "U", "S", "STRIKE", "DEL"]);
const TEXT_BLOCKS = new Set(["P", "H1", "H2", "H3"]);
const ALIGNMENTS = new Set(["left", "center", "right", "justify"]);

/** Elements never taken from the clipboard. */
const PASTE_DROP = [
	"script",
	"style",
	"link",
	"meta",
	"base",
	"title",
	"head",
	"iframe",
	"frame",
	"frameset",
	"object",
	"embed",
	"applet",
	"form",
	"input",
	"button",
	"select",
	"option",
	"textarea",
	"noscript",
	"template",
	"svg",
	"math",
	"video",
	"audio",
	"source",
	"track",
	"canvas",
	"portal",
];
const URL_ATTRS = ["href", "src", "action", "formaction", "background", "poster", "cite", "longdesc", "xlink:href"];

function body(html: string): HTMLElement {
	return new DOMParser().parseFromString(`<!doctype html><html><body>${html}</body></html>`, "text/html").body;
}

/** Links a message may carry: web, e-mail, phone and in-page anchors. */
export function isSafeLink(href: string | null | undefined): boolean {
	const h = (href ?? "").trim();
	return /^(https?:|mailto:|tel:|sms:)/i.test(h) || h.startsWith("#");
}

/** Image sources that reach the recipient: pasted images (`data:`, moved to
 * `cid:` parts when the message is built), inline parts and web images. */
export function isSafeImageSrc(src: string | null | undefined): boolean {
	const s = (src ?? "").trim();
	return /^data:image\/[a-z0-9.+-]+;base64,/i.test(s) || /^cid:\S+$/i.test(s) || /^https?:\/\/\S+$/i.test(s);
}

/** The address typed in the link dialog as a link target, or null when it
 * cannot be one (spaces, other schemes such as `javascript:`). */
export function normalizeLink(input: string): string | null {
	const url = input.trim();
	if (!url || /\s/.test(url)) return null;
	if (/^(https?:|mailto:|tel:|sms:)/i.test(url)) return url;
	if (/^[a-z][a-z0-9+.-]*:/i.test(url) && !/^[^:/@]+:\d/.test(url)) return null;
	if (/^[^@/]+@[^@/]+\.[^@/]+$/.test(url)) return `mailto:${url}`;
	return `https://${url}`;
}

/** A CSS colour as `#rrggbb` when it is one (browsers turn `#b42318` into
 * `rgb(180, 35, 24)`), lower-case; other colours as they are. */
export function hexColor(color: string | null | undefined): string | null {
	const c = (color ?? "").trim().toLowerCase();
	if (!c) return null;
	const m = /^rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})\s*(?:,\s*1(?:\.0*)?\s*)?\)$/.exec(c);
	if (!m) return c;
	return `#${m
		.slice(1, 4)
		.map((n) => Math.min(255, Number(n)).toString(16).padStart(2, "0"))
		.join("")}`;
}

/** Declarations of a style attribute, by lower-case property. */
export function styleDeclarations(style: string | null): Map<string, string> {
	const out = new Map<string, string>();
	for (const part of (style ?? "").split(";")) {
		const i = part.indexOf(":");
		if (i < 0) continue;
		const prop = part.slice(0, i).trim().toLowerCase();
		const value = part.slice(i + 1).trim();
		if (prop && value) out.set(prop, value);
	}
	return out;
}

function attrNames(el: Element): string[] {
	return Array.from(el.attributes, (a) => a.name.toLowerCase());
}

function onlyAttrs(el: Element, allowed: string[]): boolean {
	return attrNames(el).every((n) => allowed.includes(n));
}

function styleWithin(el: Element, allowed: (prop: string, value: string) => boolean): boolean {
	for (const [prop, value] of styleDeclarations(el.getAttribute("style"))) if (!allowed(prop, value)) return false;
	return true;
}

function indentStyle(prop: string, value: string): boolean {
	if (prop === "text-align") return ALIGNMENTS.has(value.toLowerCase());
	if (prop === "margin-left") {
		const m = /^(\d+)px$/.exec(value);
		return !!m && Number(m[1]) % INDENT_PX === 0 && Number(m[1]) / INDENT_PX <= MAX_INDENT;
	}
	return false;
}

function isInline(node: Node): boolean {
	return node.nodeType === 3 || (node.nodeType === 1 && INLINE_TAGS.has((node as Element).tagName));
}

function isBlank(node: Node): boolean {
	return node.nodeType === 8 || (node.nodeType === 3 && !(node.textContent ?? "").trim());
}

function childrenSimple(el: Element, inlineOnly = false): boolean {
	return Array.from(el.childNodes).every((c) => (!inlineOnly || isInline(c) || isBlank(c)) && isSimple(c));
}

/**
 * True when the node survives the editor's schema without visible change,
 * so it can be edited with the toolbar; false when it is kept as it is.
 */
export function isSimple(node: Node): boolean {
	if (node.nodeType === 3 || node.nodeType === 8) return true;
	if (node.nodeType !== 1) return false;
	const el = node as Element;
	const tag = el.tagName;
	if (MARK_TAGS.has(tag)) return el.attributes.length === 0 && childrenSimple(el, true);
	switch (tag) {
		case "BR":
		case "HR":
			return el.attributes.length === 0;
		case "SPAN":
			return onlyAttrs(el, ["style"]) && styleWithin(el, (p) => p === "color" || p === "font-size") && childrenSimple(el, true);
		case "FONT":
			return onlyAttrs(el, ["color", "size"]) && (!el.hasAttribute("size") || el.getAttribute("size")!.trim() in LEGACY_FONT_SIZES || el.getAttribute("size")!.trim() === "3") && childrenSimple(el, true);
		case "A":
			return onlyAttrs(el, ["href", "title"]) && isSafeLink(el.getAttribute("href")) && childrenSimple(el, true);
		case "IMG":
			return onlyAttrs(el, ["src", "alt", "title", "width", "height"]) && isSafeImageSrc(el.getAttribute("src"));
		case "P":
		case "H1":
		case "H2":
		case "H3":
			return onlyAttrs(el, ["style"]) && styleWithin(el, indentStyle) && childrenSimple(el, true);
		case "UL":
		case "OL":
			return (
				onlyAttrs(el, tag === "OL" ? ["start"] : []) &&
				Array.from(el.childNodes).every((c) => isBlank(c) || (c.nodeType === 1 && (c as Element).tagName === "LI" && isSimple(c)))
			);
		case "LI": {
			if (el.attributes.length) return false;
			const first = Array.from(el.childNodes).find((c) => !isBlank(c));
			// A list item opens with its text: one that opens with another
			// block would gain an empty line.
			if (first && !isInline(first) && (first as Element).tagName !== "P") return false;
			return childrenSimple(el);
		}
		case "BLOCKQUOTE":
			return onlyAttrs(el, ["type", "style"]) && childrenSimple(el);
		case "DIV": {
			const cls = el.getAttribute("class");
			if (el.attributes.length !== 1 || !cls) return false;
			if (cls === SIGNATURE_CLASS) return childrenSimple(el);
			return (MARKER_CLASSES as readonly string[]).includes(cls) && childrenSimple(el, true);
		}
		default:
			return false;
	}
}

/** `<font color size>` (older drafts and signatures) as styled spans. */
function convertFonts(root: Element) {
	for (const font of Array.from(root.querySelectorAll("font")).reverse()) {
		const span = font.ownerDocument.createElement("span");
		const style: string[] = [];
		const color = font.getAttribute("color")?.trim();
		if (color && /^[#\w(),.%\s]+$/.test(color)) style.push(`color: ${color}`);
		const size = LEGACY_FONT_SIZES[font.getAttribute("size")?.trim() ?? ""];
		if (size) style.push(`font-size: ${size}`);
		if (style.length) span.setAttribute("style", style.join("; "));
		span.append(...Array.from(font.childNodes));
		font.replaceWith(span);
	}
}

/** Drops the line break that ends a block: browsers do not show it, but the
 * editor shows a line for every break it holds. `finishForMail` puts it
 * back where it matters (an empty line at the end of a block). */
function dropTrailingBreaks(root: Element) {
	for (const block of Array.from(root.querySelectorAll("p, h1, h2, h3, li, div"))) {
		const last = block.lastChild;
		if (last?.nodeType === 1 && (last as Element).tagName === "BR") last.remove();
	}
}

/**
 * Mail HTML as the editor loads it: what the schema holds stays editable
 * with the toolbar, every run of top-level content it cannot hold is wrapped
 * in a `data-lm-raw` block kept as it is.
 */
export function prepareForEditor(html: string): string {
	const root = body(html);
	const doc = root.ownerDocument;
	// Top-level groups: each block on its own, inline content in lines.
	const groups: Node[][] = [];
	let line: Node[] | null = null;
	for (const node of Array.from(root.childNodes)) {
		if (isInline(node) || (isBlank(node) && line)) {
			if (!line) groups.push((line = []));
			line.push(node);
		} else {
			line = null;
			groups.push([node]);
		}
	}
	const out = doc.createElement("div");
	let raw: HTMLElement | null = null;
	for (const group of groups) {
		const blank = group.every(isBlank);
		if (!blank && !group.every(isSimple)) {
			if (!raw) {
				raw = doc.createElement("div");
				raw.setAttribute(RAW_ATTR, "");
				out.append(raw);
			}
			raw.append(...group);
		} else if (blank && raw) {
			// Spacing between kept parts stays with them.
			raw.append(...group);
		} else {
			raw = null;
			const holder = doc.createElement("div");
			holder.append(...group);
			convertFonts(holder);
			dropTrailingBreaks(holder);
			// An inline line ending in a break is a block of its own.
			const last = holder.lastChild;
			if (group.length > 1 && last?.nodeType === 1 && (last as Element).tagName === "BR") last.remove();
			out.append(...Array.from(holder.childNodes));
		}
	}
	// Trailing spaces and line breaks of a kept part belong outside it.
	for (const r of Array.from(out.querySelectorAll(`[${RAW_ATTR}]`))) {
		while (r.lastChild && isBlank(r.lastChild)) r.after(r.lastChild);
	}
	return out.innerHTML;
}

function outsideRaw(el: Element): boolean {
	return !el.parentElement?.closest(`[${RAW_ATTR}]`) && !el.hasAttribute(RAW_ATTR);
}

/**
 * The editor's HTML as it is sent: kept parts unwrapped, empty paragraphs
 * with a line break (so recipients see the empty line), list items without
 * the paragraph the editor puts in them.
 */
export function finishForMail(html: string): string {
	const root = body(html);
	for (const li of Array.from(root.querySelectorAll("li")).filter(outsideRaw)) {
		const paragraphs = Array.from(li.children).filter((c) => c.tagName === "P");
		const first = li.firstElementChild;
		if (paragraphs.length === 1 && first === paragraphs[0] && first.attributes.length === 0 && first.firstChild) first.replaceWith(...Array.from(first.childNodes));
	}
	const markers = MARKER_CLASSES.map((c) => `div.${c}`).join(", ");
	for (const el of Array.from(root.querySelectorAll(`p, h1, h2, h3, li, ${markers}`)).filter(outsideRaw)) {
		const doc = el.ownerDocument;
		const last = el.lastChild;
		// A block ending in a line break shows an empty line in the editor;
		// mail readers need a second break to show it.
		if (last?.nodeType === 1 && (last as Element).tagName === "BR") el.append(doc.createElement("br"));
		else if (!el.firstChild && el.tagName !== "DIV") el.append(doc.createElement("br"));
	}
	// Quotes made with the toolbar look the same to recipients.
	for (const quote of Array.from(root.querySelectorAll("blockquote")).filter(outsideRaw)) {
		if (!quote.hasAttribute("style")) quote.setAttribute("style", QUOTE_STYLE);
	}
	for (const raw of Array.from(root.querySelectorAll(`[${RAW_ATTR}]`)).reverse()) raw.replaceWith(...Array.from(raw.childNodes));
	return root.innerHTML;
}

/** Puts `parts` (the live HTML of each kept part, in document order) into
 * the `data-lm-raw` blocks of the editor's HTML. */
export function fillRawParts(html: string, parts: string[]): string {
	if (!parts.length) return html;
	const root = body(html);
	const blocks = Array.from(root.querySelectorAll(`[${RAW_ATTR}]`)).filter((el) => !el.parentElement?.closest(`[${RAW_ATTR}]`));
	blocks.forEach((el, i) => {
		if (i < parts.length) el.innerHTML = parts[i];
	});
	return root.innerHTML;
}

/** Pasted HTML without anything active or external to the message:
 * scripts, styles, frames, forms, event handlers, unsafe links and images
 * that recipients could not see (`blob:`, `file:`). The editor's schema then
 * keeps only what it knows. */
export function cleanPastedHtml(html: string): string {
	const doc = new DOMParser().parseFromString(html, "text/html");
	const root = doc.body;
	for (const el of Array.from(root.querySelectorAll(PASTE_DROP.join(",")))) el.remove();
	const walker = doc.createTreeWalker(root, 128 /* NodeFilter.SHOW_COMMENT */);
	const comments: Node[] = [];
	while (walker.nextNode()) comments.push(walker.currentNode);
	for (const c of comments) c.parentNode?.removeChild(c);
	for (const el of Array.from(root.querySelectorAll("*"))) {
		for (const name of attrNames(el)) {
			if (name.startsWith("on") || name === "srcset" || name === "style" && /expression\s*\(|url\s*\(|javascript:/i.test(el.getAttribute(name) ?? "")) {
				el.removeAttribute(name);
			}
		}
		if (el.tagName === "IMG") {
			if (!isSafeImageSrc(el.getAttribute("src"))) el.remove();
			continue;
		}
		for (const name of URL_ATTRS) {
			if (!el.hasAttribute(name)) continue;
			if (name === "href" && el.tagName === "A" && isSafeLink(el.getAttribute(name))) continue;
			el.removeAttribute(name);
		}
	}
	return root.innerHTML;
}

/** The signature block of a message body. The `-- ` line opens the
 * signature's first paragraph, so the editor shows no empty line after it. */
export function signatureBlock(signature: string | null | undefined): string {
	const sig = (signature ?? "").trim();
	if (!sig) return "";
	const root = body(sig);
	const first = Array.from(root.childNodes).find((n) => !isBlank(n));
	if (first?.nodeType === 1 && (first as Element).tagName === "P" && (first as Element).attributes.length === 0) {
		const p = first as Element;
		p.prepend(root.ownerDocument.createTextNode("-- "), root.ownerDocument.createElement("br"));
		return `<div class="${SIGNATURE_CLASS}">${root.innerHTML}</div>`;
	}
	return `<div class="${SIGNATURE_CLASS}">-- <br>${sig}</div>`;
}

function escapeText(s: string): string {
	return s.replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]!);
}

function lines(text: string): string {
	return escapeText(text).replace(/\r?\n/g, "<br>");
}

/**
 * A plain-text body as the editor's HTML: the text as one paragraph with its
 * line breaks, and the signature (`signatureText`, as the plain-text body
 * carries it), when found, as the signature block `signatureHtml`, so that
 * changing the sender still swaps it.
 */
export function plainToHtml(text: string, signatureText = "", signatureHtml = ""): string {
	const at = signatureText && signatureHtml ? text.indexOf(signatureText) : -1;
	if (at < 0) return lines(text);
	// The line break that ends the text before the signature, and the one
	// that ends the signature, are the paragraphs' own.
	const before = text.slice(0, at).replace(/\r?\n$/, "");
	const after = text.slice(at + signatureText.length).replace(/^\r?\n/, "");
	const gapAfter = /^\r?\n/.test(after);
	const rest = after.replace(/^(\r?\n)+/, "");
	return [
		before ? `<p>${lines(before)}</p><p><br></p>` : "",
		signatureHtml,
		rest ? `${gapAfter ? "<p><br></p>" : ""}<p>${lines(rest)}</p>` : "",
	].join("");
}
