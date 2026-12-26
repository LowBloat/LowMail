/**
 * The compose editor's schema: Tiptap's starter kit and the few extensions
 * mail needs, all rendered with inline styles (colour, size, alignment,
 * indent) so recipients see the formatting without a stylesheet. Also the
 * nodes for LowMail's own blocks: the signature, the headers of quoted and
 * forwarded mail, and the parts kept as they are (`data-lm-raw`).
 */
import { Extension, Node, type AnyExtension, type CommandProps, type NodeViewRenderer } from "@tiptap/core";
import type { Node as PMNode } from "@tiptap/pm/model";
import { StarterKit } from "@tiptap/starter-kit";
import { Color, FontSize, TextStyle } from "@tiptap/extension-text-style";
import { TextAlign } from "@tiptap/extension-text-align";
import { Image } from "@tiptap/extension-image";
import { Placeholder } from "@tiptap/extensions";
import { INDENT_PX, MARKER_CLASSES, MAX_INDENT, RAW_ATTR, SIGNATURE_CLASS } from "./html";
import { isSafeLink } from "../links";

declare module "@tiptap/core" {
	interface Commands<ReturnType> {
		mailIndent: {
			/** Indents the paragraphs in the selection, or nests the list item. */
			indent: () => ReturnType;
			/** Undoes `indent`. */
			outdent: () => ReturnType;
		};
	}
}

const INDENTED = ["paragraph", "heading"];

/** Paragraph and heading indent, as `margin-left` steps. */
const Indent = Extension.create({
	name: "mailIndent",
	addGlobalAttributes() {
		return [
			{
				types: INDENTED,
				attributes: {
					indent: {
						default: 0,
						parseHTML: (el: HTMLElement) => {
							const px = parseFloat(el.style.marginLeft || "0");
							return Number.isFinite(px) ? Math.min(MAX_INDENT, Math.max(0, Math.round(px / INDENT_PX))) : 0;
						},
						renderHTML: (attrs: Record<string, unknown>) => (Number(attrs.indent) > 0 ? { style: `margin-left: ${Number(attrs.indent) * INDENT_PX}px` } : {}),
					},
				},
			},
		];
	},
	addCommands() {
		const step =
			(delta: number) =>
			() =>
			({ editor, state, tr, dispatch }: CommandProps) => {
				if (editor.isActive("listItem")) return delta > 0 ? editor.commands.sinkListItem("listItem") : editor.commands.liftListItem("listItem");
				const { from, to } = state.selection;
				let changed = false;
				state.doc.nodesBetween(from, to, (node, pos) => {
					if (!INDENTED.includes(node.type.name)) return true;
					const indent = Math.min(MAX_INDENT, Math.max(0, Number(node.attrs.indent ?? 0) + delta));
					if (indent !== node.attrs.indent) {
						if (dispatch) tr.setNodeMarkup(pos, undefined, { ...node.attrs, indent });
						changed = true;
					}
					return false;
				});
				return changed;
			};
		return { indent: step(1), outdent: step(-1) };
	},
	addKeyboardShortcuts() {
		return {
			"Mod-]": () => this.editor.commands.indent(),
			"Mod-[": () => this.editor.commands.outdent(),
			"Mod-Shift-x": () => this.editor.commands.toggleStrike(),
		};
	},
});

/** Quotes keep the attributes of a quoted message (`type="cite"`, style). */
const QuoteAttributes = Extension.create({
	name: "mailQuoteAttributes",
	addGlobalAttributes() {
		const kept = (name: string) => ({
			default: null,
			parseHTML: (el: HTMLElement) => el.getAttribute(name),
			renderHTML: (attrs: Record<string, unknown>) => (attrs[name] ? { [name]: String(attrs[name]) } : {}),
		});
		return [{ types: ["blockquote"], attributes: { type: kept("type"), style: kept("style") } }];
	},
});

/** The signature of the chosen identity, found again when it changes. */
const Signature = Node.create({
	name: "signature",
	group: "block",
	content: "block+",
	defining: true,
	parseHTML() {
		return [{ tag: `div.${SIGNATURE_CLASS}`, priority: 60 }];
	},
	renderHTML() {
		return ["div", { class: SIGNATURE_CLASS }, 0];
	},
});

/** The line above a quoted message and the header of a forwarded one. */
const MailMarker = Node.create({
	name: "mailMarker",
	group: "block",
	content: "inline*",
	defining: true,
	addAttributes() {
		return {
			class: {
				default: MARKER_CLASSES[0],
				parseHTML: (el: HTMLElement) => el.getAttribute("class"),
				renderHTML: (attrs: Record<string, unknown>) => ({ class: String(attrs.class) }),
			},
		};
	},
	parseHTML() {
		return MARKER_CLASSES.map((c) => ({ tag: `div.${c}`, priority: 60 }));
	},
	renderHTML({ HTMLAttributes }) {
		return ["div", HTMLAttributes, 0];
	},
});

export interface MailSchemaOptions {
	/** Shown while the body is empty. */
	placeholder?: () => string;
	/** Draws the kept parts in a live editor (absent when only converting). */
	rawView?: NodeViewRenderer;
}

/** Mail the schema cannot hold, kept as it is (see `prepareForEditor`). */
function mailHtml(view?: NodeViewRenderer) {
	return Node.create({
		name: "mailHtml",
		group: "block",
		atom: true,
		selectable: true,
		draggable: false,
		addAttributes() {
			return { html: { default: "", rendered: false, parseHTML: (el: HTMLElement) => el.innerHTML } };
		},
		parseHTML() {
			return [{ tag: `div[${RAW_ATTR}]`, priority: 1000 }];
		},
		renderHTML({ node }: { node: PMNode }) {
			// Built in an inert document: nothing in it loads or runs.
			const wrap = document.implementation.createHTMLDocument("").createElement("div");
			wrap.setAttribute(RAW_ATTR, "");
			wrap.innerHTML = String(node.attrs.html ?? "");
			return wrap;
		},
		...(view ? { addNodeView: () => view } : {}),
	});
}

export function mailExtensions(options: MailSchemaOptions = {}): AnyExtension[] {
	const extensions: AnyExtension[] = [
		StarterKit.configure({
			code: false,
			codeBlock: false,
			heading: { levels: [1, 2, 3] },
			link: {
				openOnClick: false,
				autolink: true,
				linkOnPaste: true,
				defaultProtocol: "https",
				protocols: ["mailto", "tel", "sms"],
				HTMLAttributes: { target: null, rel: null, class: null },
				isAllowedUri: (url: string) => isSafeLink(url),
			},
		}),
		TextStyle,
		Color,
		FontSize,
		TextAlign.configure({ types: ["heading", "paragraph"], alignments: ["left", "center", "right", "justify"] }),
		Image.configure({ inline: true, allowBase64: true }),
		Indent,
		QuoteAttributes,
		Signature,
		MailMarker,
		mailHtml(options.rawView),
	];
	if (options.placeholder) extensions.push(Placeholder.configure({ placeholder: options.placeholder, showOnlyWhenEditable: true }));
	return extensions;
}
