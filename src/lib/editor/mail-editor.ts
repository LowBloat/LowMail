/**
 * The compose editor: Tiptap mounted in the editor's frame, with the mail
 * schema, pasted and dropped images as inline `data:` images (moved to
 * `cid:` parts when the message is built), cleaned pasted HTML and the
 * toolbar's commands. Loaded on demand, so the app's first load stays small.
 */
import { Editor } from "@tiptap/core";
import { DOMParser as PMDOMParser } from "@tiptap/pm/model";
import { EditorState, Selection, type Transaction } from "@tiptap/pm/state";
import type { EditorView } from "@tiptap/pm/view";
import { FONT_SIZES, cleanPastedHtml, fillRawParts, finishForMail, hexColor, isSafeImageSrc, prepareForEditor } from "./html";
import { clickedLink } from "../links";
import { enterSelectedPart, islandView, liveRawParts } from "./island";
import { mailExtensions } from "./schema";

export type TextSize = "small" | "normal" | "large" | "huge" | "h1" | "h2";
export type Alignment = "left" | "center" | "right";

export interface ToolbarState {
	bold: boolean;
	italic: boolean;
	underline: boolean;
	strike: boolean;
	bulletList: boolean;
	orderedList: boolean;
	blockquote: boolean;
	link: boolean;
	align: Alignment;
	size: TextSize | null;
	color: string | null;
	/** The caret is in a part kept as it is: the toolbar does not apply. */
	inPart: boolean;
}

export type ToolbarCommand =
	| "bold"
	| "italic"
	| "underline"
	| "strike"
	| "bulletList"
	| "orderedList"
	| "indent"
	| "outdent"
	| "blockquote"
	| "clear"
	| "undo"
	| "redo";

export interface LinkInfo {
	href: string;
	/** The selection is empty and not on a link: the dialog asks for a text. */
	needsText: boolean;
}

export interface MailEditorOptions {
	/** The element inside the frame the editor goes into. */
	root: HTMLElement;
	/** Accessible name of the body. */
	label: () => string;
	placeholder: () => string;
	partLabel: () => string;
	removePartLabel: () => string;
	/** The content changed (typed, pasted, formatted). */
	onChange: () => void;
	onState: (state: ToolbarState) => void;
	/** Every key pressed in the frame, before the editor handles it. */
	onKeydown: (e: KeyboardEvent) => void;
	/** Files other than images dropped on the body. */
	onFiles: (files: File[]) => void;
	/** A link clicked to be opened, not edited. */
	onOpenLink: (href: string) => void;
}

export function readImage(file: File): Promise<string> {
	return new Promise((resolve, reject) => {
		const reader = new FileReader();
		reader.onload = () => resolve(String(reader.result));
		reader.onerror = () => reject(reader.error);
		reader.readAsDataURL(file);
	});
}

function imageFiles(list: FileList | null | undefined): File[] {
	return Array.from(list ?? []).filter((f) => f.type.startsWith("image/"));
}

export class MailEditor {
	readonly editor: Editor;
	private readonly options: MailEditorOptions;
	private readonly doc: Document;
	private inPart = false;

	constructor(options: MailEditorOptions) {
		this.options = options;
		this.doc = options.root.ownerDocument;
		this.editor = new Editor({
			element: options.root,
			injectCSS: false,
			extensions: mailExtensions({
				placeholder: options.placeholder,
				rawView: islandView({ label: options.partLabel, removeLabel: options.removePartLabel, onInput: () => options.onChange(), readImage }),
			}),
			editorProps: {
				attributes: () => ({ spellcheck: "true", "aria-multiline": "true", "aria-label": options.label() }),
				transformPastedHTML: (html) => cleanPastedHtml(html),
				handlePaste: (view, event) => {
					const images = imageFiles(event.clipboardData?.files);
					if (!images.length) return false;
					void this.insertImages(images, view.state.selection.from);
					return true;
				},
				handleDrop: (view, event, _slice, moved) => {
					if (moved) return false;
					const files = Array.from(event.dataTransfer?.files ?? []);
					if (!files.length) return false;
					const at = view.posAtCoords({ left: event.clientX, top: event.clientY })?.pos ?? view.state.selection.from;
					const images = files.filter((f) => f.type.startsWith("image/"));
					if (images.length) void this.insertImages(images, at);
					const others = files.filter((f) => !f.type.startsWith("image/"));
					if (others.length) options.onFiles(others);
					return true;
				},
				handleKeyDown: (view, event) => {
					// Typing on a kept part selected as a whole goes into it
					// instead of replacing it.
					if (event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey) return enterSelectedPart(view, event.key);
					return false;
				},
			},
			onUpdate: () => options.onChange(),
			onTransaction: ({ transaction }: { transaction: Transaction }) => {
				if (transaction.docChanged || transaction.selectionSet || transaction.storedMarksSet) this.emitState();
			},
			onFocus: () => this.emitState(),
		});
		this.doc.addEventListener("keydown", this.onKeydown, true);
		this.doc.addEventListener("focusin", this.onFocusChange);
		this.doc.addEventListener("focusout", this.onFocusChange);
		// Files dropped outside the text (below it) must not open in the frame.
		this.doc.addEventListener("dragover", this.onDragOver);
		this.doc.addEventListener("drop", this.onDropOutside);
		this.doc.addEventListener("click", this.onClick, true);
		this.doc.addEventListener("auxclick", this.onClick, true);
	}

	private get view(): EditorView {
		return this.editor.view;
	}

	private onKeydown = (e: KeyboardEvent) => this.options.onKeydown(e);

	private onFocusChange = () => {
		setTimeout(() => {
			const active = this.doc.activeElement as Element | null;
			const inPart = !!active?.closest?.(".lm-raw__body");
			if (inPart !== this.inPart) {
				this.inPart = inPart;
				this.emitState();
			}
		}, 0);
	};

	private onDragOver = (e: DragEvent) => {
		if (e.dataTransfer?.types.includes("Files")) e.preventDefault();
	};

	private onDropOutside = (e: DragEvent) => {
		if (e.defaultPrevented || !e.dataTransfer?.files.length) return;
		e.preventDefault();
		const files = Array.from(e.dataTransfer.files);
		const images = files.filter((f) => f.type.startsWith("image/"));
		if (images.length) void this.insertImages(images, this.view.state.doc.content.size);
		const others = files.filter((f) => !f.type.startsWith("image/"));
		if (others.length) this.options.onFiles(others);
	};

	private onClick = (e: MouseEvent) => {
		const link = clickedLink(e);
		if (!link) return;
		// Links stay editable: a click places the caret in them. With Ctrl or
		// Command, or the middle button, it opens them.
		e.preventDefault();
		if (e.button === 1 || e.ctrlKey || e.metaKey) this.options.onOpenLink(link.getAttribute("href") ?? "");
	};

	private emitState() {
		const e = this.editor;
		if (e.isDestroyed) return;
		const style = e.getAttributes("textStyle") as { fontSize?: string; color?: string };
		let size: TextSize | null = null;
		if (e.isActive("heading", { level: 1 })) size = "h1";
		else if (e.isActive("heading", { level: 2 })) size = "h2";
		else if (!style.fontSize) size = e.isActive("heading") ? null : "normal";
		else for (const [name, value] of Object.entries(FONT_SIZES)) if (style.fontSize === value) size = name as TextSize;
		this.options.onState({
			bold: e.isActive("bold"),
			italic: e.isActive("italic"),
			underline: e.isActive("underline"),
			strike: e.isActive("strike"),
			bulletList: e.isActive("bulletList"),
			orderedList: e.isActive("orderedList"),
			blockquote: e.isActive("blockquote"),
			link: e.isActive("link"),
			align: e.isActive({ textAlign: "center" }) ? "center" : e.isActive({ textAlign: "right" }) ? "right" : "left",
			size,
			color: hexColor(style.color),
			inPart: this.inPart,
		});
	}

	/** Replaces the body (a new message, another identity, the format). */
	load(html: string) {
		const holder = new DOMParser().parseFromString(`<!doctype html><body>${prepareForEditor(html)}</body>`, "text/html").body;
		let doc = PMDOMParser.fromSchema(this.editor.schema).parse(holder);
		// A line to write after a closing quote or signature, added now so it
		// does not count as an edit on the first keystroke.
		if (doc.lastChild?.type.name !== "paragraph") doc = doc.copy(doc.content.addToEnd(this.editor.schema.nodes.paragraph.create()));
		const old = this.view.state;
		// A fresh state: undo does not go back to the previous body.
		this.view.updateState(EditorState.create({ doc, plugins: old.plugins, selection: Selection.atStart(doc) }));
		this.emitState();
	}

	/** The body as it is sent. */
	html(): string {
		return finishForMail(fillRawParts(this.editor.getHTML(), liveRawParts(this.view)));
	}

	focus() {
		this.editor.commands.focus();
	}

	run(command: ToolbarCommand) {
		const c = this.editor.chain().focus();
		switch (command) {
			case "bold":
				c.toggleBold();
				break;
			case "italic":
				c.toggleItalic();
				break;
			case "underline":
				c.toggleUnderline();
				break;
			case "strike":
				c.toggleStrike();
				break;
			case "bulletList":
				c.toggleBulletList();
				break;
			case "orderedList":
				c.toggleOrderedList();
				break;
			case "indent":
				c.indent();
				break;
			case "outdent":
				c.outdent();
				break;
			case "blockquote":
				c.toggleBlockquote();
				break;
			case "clear":
				for (const mark of ["bold", "italic", "underline", "strike", "textStyle"]) c.unsetMark(mark);
				c.unsetTextAlign().command(({ tr, state }) => {
					state.doc.nodesBetween(state.selection.from, state.selection.to, (node, pos) => {
						if (node.attrs.indent) tr.setNodeMarkup(pos, undefined, { ...node.attrs, indent: 0 });
					});
					return true;
				});
				break;
			case "undo":
				c.undo();
				break;
			case "redo":
				c.redo();
				break;
		}
		c.run();
	}

	setSize(size: TextSize) {
		const c = this.editor.chain().focus();
		if (size === "h1" || size === "h2") {
			c.unsetFontSize().toggleHeading({ level: size === "h1" ? 1 : 2 });
		} else {
			if (this.editor.isActive("heading")) c.setParagraph();
			if (size === "normal") c.unsetFontSize();
			else c.setFontSize(FONT_SIZES[size]);
		}
		c.run();
	}

	setColor(color: string | null) {
		const c = this.editor.chain().focus();
		if (color) c.setColor(color);
		else c.unsetColor();
		c.run();
	}

	setAlign(align: Alignment) {
		const c = this.editor.chain().focus();
		if (align === "left") c.unsetTextAlign();
		else c.setTextAlign(align);
		c.run();
	}

	/** The link at the caret, for the link dialog. */
	linkInfo(): LinkInfo {
		const e = this.editor;
		const href = e.isActive("link") ? String(e.getAttributes("link").href ?? "") : "";
		return { href, needsText: !href && e.state.selection.empty };
	}

	/** Sets the link of the selection (or the link at the caret); with
	 * nothing selected, inserts `text` linked. */
	setLink(href: string, text = "") {
		const e = this.editor;
		if (e.isActive("link")) e.chain().focus().extendMarkRange("link").setLink({ href }).run();
		else if (!e.state.selection.empty) e.chain().focus().setLink({ href }).run();
		else {
			const label = text.trim() || href.replace(/^mailto:/i, "");
			// What is typed next is not part of the link.
			e.chain()
				.focus()
				.insertContent({ type: "text", text: label, marks: [{ type: "link", attrs: { href } }] })
				.unsetMark("link")
				.run();
		}
	}

	unsetLink() {
		this.editor.chain().focus().extendMarkRange("link").unsetLink().run();
	}

	/** The selected text (paragraphs separated by a blank line), for the AI
	 * assistant's rewrite; `null` when nothing is selected. */
	selectedText(): { text: string; from: number; to: number } | null {
		const { from, to, empty } = this.editor.state.selection;
		if (empty) return null;
		const text = this.editor.state.doc.textBetween(from, to, "\n\n", "\n");
		return text.trim() ? { text, from, to } : null;
	}

	/** Inserts plain text (the AI assistant's draft or rewrite) at the caret,
	 * or in place of `range`: blank lines make paragraphs, single line ends
	 * line breaks. Text only, so nothing in it can become markup. Undo takes
	 * it back. */
	insertPlainText(text: string, range?: { from: number; to: number }) {
		if (this.editor.isDestroyed) return;
		const lines = (p: string) => p.split("\n").flatMap((line, i) => [...(i ? [{ type: "hardBreak" }] : []), ...(line ? [{ type: "text", text: line }] : [])]);
		const paragraphs = text.split(/\n{2,}/).filter((p) => p.trim());
		if (!paragraphs.length) return;
		const content = paragraphs.length === 1 ? lines(paragraphs[0]) : paragraphs.map((p) => ({ type: "paragraph", content: lines(p) }));
		const size = this.editor.state.doc.content.size;
		const chain = this.editor.chain().focus();
		if (range) chain.insertContentAt({ from: Math.min(range.from, size), to: Math.min(range.to, size) }, content);
		else chain.insertContent(content);
		chain.run();
	}

	/** Inserts images as inline `data:` images at `pos` (the caret by default). */
	async insertImages(files: File[], pos?: number) {
		const urls = (await Promise.all(files.filter((f) => f.type.startsWith("image/")).map((f) => readImage(f).catch(() => "")))).filter(isSafeImageSrc);
		if (!urls.length || this.editor.isDestroyed) return;
		const at = Math.min(pos ?? this.editor.state.selection.from, this.editor.state.doc.content.size);
		this.editor
			.chain()
			.focus()
			.insertContentAt(
				at,
				urls.map((src) => ({ type: "image", attrs: { src, alt: "" } })),
			)
			.run();
	}

	destroy() {
		this.doc.removeEventListener("keydown", this.onKeydown, true);
		this.doc.removeEventListener("focusin", this.onFocusChange);
		this.doc.removeEventListener("focusout", this.onFocusChange);
		this.doc.removeEventListener("dragover", this.onDragOver);
		this.doc.removeEventListener("drop", this.onDropOutside);
		this.doc.removeEventListener("click", this.onClick, true);
		this.doc.removeEventListener("auxclick", this.onClick, true);
		this.editor.destroy();
	}
}
