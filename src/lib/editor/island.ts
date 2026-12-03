/**
 * How the editor shows a part of the message it keeps as it is (quoted or
 * forwarded mail it cannot hold, see `prepareForEditor`): the HTML itself,
 * editable in place by the browser, with a button to remove it.
 *
 * Typing inside it does not go through the editor's transactions (each one
 * would move the caret out of it); the part is written back when it loses
 * focus, and `liveRawParts` reads the parts as they are for the HTML the
 * editor hands over meanwhile.
 */
import type { NodeViewRenderer } from "@tiptap/core";
import type { Node as PMNode } from "@tiptap/pm/model";
import { NodeSelection, Selection, type EditorState } from "@tiptap/pm/state";
import type { EditorView } from "@tiptap/pm/view";
import { cleanPastedHtml, isSafeImageSrc } from "./html";

const BODY_CLASS = "lm-raw__body";

export interface IslandOptions {
	/** Accessible name of the editable part. */
	label: () => string;
	/** Name of the remove button. */
	removeLabel: () => string;
	/** Called on every change typed inside a part. */
	onInput: () => void;
	/** Images pasted or dropped inside a part, read as `data:` URLs. */
	readImage: (file: File) => Promise<string>;
}

function topLevelBodies(view: EditorView): HTMLElement[] {
	return Array.from(view.dom.querySelectorAll<HTMLElement>(`.${BODY_CLASS}`)).filter((el) => !el.parentElement?.closest(`.${BODY_CLASS}`));
}

/** The HTML of each kept part as it is now, in document order. */
export function liveRawParts(view: EditorView): string[] {
	return topLevelBodies(view).map((el) => el.innerHTML);
}

function placeCaret(body: HTMLElement, atEnd: boolean) {
	const doc = body.ownerDocument;
	const range = doc.createRange();
	range.selectNodeContents(body);
	range.collapse(!atEnd);
	const sel = doc.getSelection();
	sel?.removeAllRanges();
	sel?.addRange(range);
}

function insertNodes(body: HTMLElement, nodes: Node[]) {
	const sel = body.ownerDocument.getSelection();
	if (!sel?.rangeCount || !nodes.length) return;
	const range = sel.getRangeAt(0);
	if (!body.contains(range.commonAncestorContainer)) return;
	range.deleteContents();
	const frag = body.ownerDocument.createDocumentFragment();
	frag.append(...nodes);
	const last = nodes[nodes.length - 1];
	range.insertNode(frag);
	range.setStartAfter(last);
	range.collapse(true);
	sel.removeAllRanges();
	sel.addRange(range);
}

function textNodes(doc: Document, text: string): Node[] {
	const out: Node[] = [];
	text.replace(/\r\n?/g, "\n")
		.split("\n")
		.forEach((line, i) => {
			if (i > 0) out.push(doc.createElement("br"));
			if (line) out.push(doc.createTextNode(line));
		});
	return out;
}

/** Moves the editor's caret next to the part at `pos` and focuses it. */
function leave(view: EditorView, pos: number, size: number, forward: boolean) {
	const state: EditorState = view.state;
	const $pos = state.doc.resolve(forward ? pos + size : pos);
	const sel = Selection.findFrom($pos, forward ? 1 : -1, true) ?? Selection.near($pos, forward ? 1 : -1);
	view.focus();
	view.dispatch(state.tr.setSelection(sel).scrollIntoView());
}

/** Enters the part selected as a whole (arrow keys reach it that way). */
export function enterSelectedPart(view: EditorView, text?: string): boolean {
	const sel = view.state.selection;
	if (!(sel instanceof NodeSelection) || sel.node.type.name !== "mailHtml") return false;
	const body = (view.nodeDOM(sel.from) as HTMLElement | null)?.querySelector<HTMLElement>(`.${BODY_CLASS}`);
	if (!body) return false;
	body.focus();
	placeCaret(body, false);
	if (text) {
		insertNodes(body, textNodes(body.ownerDocument, text));
		body.dispatchEvent(new Event("input", { bubbles: true }));
	}
	return true;
}

export function islandView(options: IslandOptions): NodeViewRenderer {
	return ({ node, view, getPos }) => {
		const doc = view.dom.ownerDocument;
		let current: PMNode = node;
		const dom = doc.createElement("div");
		dom.className = "lm-raw";
		dom.contentEditable = "false";
		const body = doc.createElement("div");
		body.className = BODY_CLASS;
		body.contentEditable = "true";
		body.spellcheck = true;
		body.setAttribute("role", "textbox");
		body.setAttribute("aria-multiline", "true");
		body.setAttribute("aria-label", options.label());
		body.innerHTML = String(node.attrs.html ?? "");
		const remove = doc.createElement("button");
		remove.type = "button";
		remove.className = "lm-raw__remove";
		remove.textContent = "×";
		remove.setAttribute("aria-label", options.removeLabel());
		remove.title = options.removeLabel();
		dom.append(body, remove);

		const position = () => {
			const pos = getPos();
			return typeof pos === "number" ? pos : null;
		};

		/** Writes the part back into the editor's document. */
		const commit = () => {
			const html = body.innerHTML;
			const pos = position();
			if (pos === null || html === current.attrs.html || view.isDestroyed) return;
			// The editor reads the selection the user left in it first, so
			// writing the part does not move the caret back.
			(view as unknown as { domObserver?: { flush?: () => void } }).domObserver?.flush?.();
			view.dispatch(view.state.tr.setNodeMarkup(pos, undefined, { ...current.attrs, html }));
		};

		const selectionInside = () => {
			const sel = doc.getSelection();
			return !!sel?.anchorNode && body.contains(sel.anchorNode);
		};
		const caretAt = (x: number, y: number) => {
			const range = doc.caretRangeFromPoint?.(x, y);
			if (!range || !body.contains(range.startContainer)) return placeCaret(body, false);
			const sel = doc.getSelection();
			sel?.removeAllRanges();
			sel?.addRange(range);
		};

		body.addEventListener("input", () => options.onInput());
		// A click on an image or on empty space focuses the part but leaves the
		// caret where it was (in the editor's text, where typing would then
		// go): the caret follows the focus into the part.
		let pressing = false;
		body.addEventListener("mousedown", () => (pressing = true));
		body.addEventListener("blur", () => (pressing = false));
		body.addEventListener("focus", () => {
			setTimeout(() => {
				// A click places the caret on mouse up.
				if (!pressing && doc.activeElement === body && !selectionInside()) placeCaret(body, false);
			}, 0);
		});
		body.addEventListener("mouseup", (e) => {
			pressing = false;
			const { clientX, clientY } = e;
			setTimeout(() => {
				if (doc.activeElement === body && !selectionInside()) caretAt(clientX, clientY);
			}, 0);
		});
		body.addEventListener("focusout", () => {
			setTimeout(() => {
				const sel = doc.getSelection();
				const inside = doc.hasFocus() && !!sel?.anchorNode && body.contains(sel.anchorNode);
				if (!inside) commit();
			}, 0);
		});
		body.addEventListener("paste", (e) => {
			// Native paste would bring the clipboard's HTML in unchecked.
			e.preventDefault();
			const data = e.clipboardData;
			if (!data) return;
			const images = Array.from(data.files).filter((f) => f.type.startsWith("image/"));
			if (images.length) {
				void Promise.all(images.map(options.readImage)).then((urls) => {
					const nodes = urls.filter(isSafeImageSrc).map((src) => Object.assign(doc.createElement("img"), { src, alt: "" }));
					insertNodes(body, nodes);
					options.onInput();
				});
				return;
			}
			const html = data.getData("text/html");
			if (html) {
				const holder = doc.createElement("div");
				holder.innerHTML = cleanPastedHtml(html);
				insertNodes(body, Array.from(holder.childNodes));
			} else insertNodes(body, textNodes(doc, data.getData("text/plain")));
			options.onInput();
		});
		body.addEventListener("drop", (e) => {
			e.preventDefault();
			const text = e.dataTransfer?.getData("text/plain");
			if (text && !e.dataTransfer?.files.length) {
				insertNodes(body, textNodes(doc, text));
				options.onInput();
			}
		});
		body.addEventListener("keydown", (e) => {
			if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
			const sel = doc.getSelection();
			if (!sel?.rangeCount || !sel.isCollapsed) return;
			const range = sel.getRangeAt(0);
			const edge = doc.createRange();
			edge.selectNodeContents(body);
			const pos = position();
			if (pos === null) return;
			// Arrow keys at the first or last character leave the part.
			if (e.key === "ArrowUp" || e.key === "ArrowLeft") {
				edge.setEnd(range.startContainer, range.startOffset);
				if (edge.toString() === "" && !edge.cloneContents().querySelector("img")) {
					e.preventDefault();
					commit();
					leave(view, pos, current.nodeSize, false);
				}
			} else if (e.key === "ArrowDown" || e.key === "ArrowRight") {
				edge.setStart(range.endContainer, range.endOffset);
				if (edge.toString() === "" && !edge.cloneContents().querySelector("img")) {
					e.preventDefault();
					commit();
					leave(view, pos, current.nodeSize, true);
				}
			} else if (e.key === "Escape") {
				e.preventDefault();
				commit();
				view.focus();
				view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
			}
		});
		remove.addEventListener("mousedown", (e) => e.preventDefault());
		remove.addEventListener("click", (e) => {
			e.preventDefault();
			const pos = position();
			if (pos === null) return;
			view.focus();
			view.dispatch(view.state.tr.delete(pos, pos + current.nodeSize).scrollIntoView());
		});

		return {
			dom,
			update(next) {
				if (next.type !== current.type) return false;
				current = next;
				if (next.attrs.html !== body.innerHTML) body.innerHTML = String(next.attrs.html ?? "");
				body.setAttribute("aria-label", options.label());
				return true;
			},
			stopEvent(event) {
				const target = event.target as Node | null;
				return !!target && (body.contains(target) || remove.contains(target));
			},
			ignoreMutation() {
				return true;
			},
			selectNode() {
				dom.classList.add("ProseMirror-selectednode");
			},
			deselectNode() {
				dom.classList.remove("ProseMirror-selectednode");
			},
		};
	};
}
