<script lang="ts">
	/**
	 * Rich-text editor (Tiptap) inside a sandboxed frame of its own: quoted
	 * mail keeps its look without restyling the app, the app's styles do not
	 * restyle it, and nothing pasted can run or load (the frame has no
	 * scripts and its own Content-Security-Policy). The editor's code loads
	 * when the first editor opens.
	 */
	import {
		Button,
		Dialog,
		DropdownMenu,
		DropdownMenuRadioGroup,
		DropdownMenuRadioItem,
		DropdownMenuSeparator,
		Popover,
		Flex,
		Stack,
		TextField,
		Tooltip,
		colorScheme,
	} from "@codeatlasdev/ui";
	import { focusTextField } from "@codeatlasdev/ui/actions";
	import {
		AlignCenter,
		AlignLeft,
		AlignRight,
		Bold,
		Image,
		IndentDecrease,
		IndentIncrease,
		Italic,
		Link,
		List,
		ListOrdered,
		Palette,
		Quote,
		RemoveFormatting,
		Strikethrough,
		Type,
		Underline,
	} from "@lucide/svelte";
	import { IS_MAC, shortcutLabel } from "../../app-menu";
	import { frameTheme } from "../../frame-theme";
	import { ROOT_ID, applyFrameTheme, frameShell, frameThemeCss } from "../../editor/frame";
	import { normalizeLink } from "../../links";
	import { frameSandbox } from "../../mail-frame";
	import { follow } from "../../open-link";
	import type { Alignment, MailEditor, TextSize, ToolbarCommand, ToolbarState } from "../../editor/mail-editor";
	import { t } from "../../i18n/index.svelte";

	let {
		html,
		version = 0,
		onchange,
		minHeight = 240,
		placeholder = "",
		onkeydown,
		onfiles,
		label,
	}: {
		html: string;
		/** Accessible name of the text (the message body by default). */
		label?: string;
		/** Bumped when `html` was replaced from outside and must be reloaded. */
		version?: number;
		onchange: (html: string) => void;
		minHeight?: number;
		placeholder?: string;
		onkeydown?: (e: KeyboardEvent) => void;
		/** Files other than images dropped on the body. */
		onfiles?: (files: File[]) => void;
	} = $props();

	const COLORS = ["#171a17", "#4f584f", "#b42318", "#c2410c", "#a16207", "#247a48", "#4d7100", "#1f5fa8", "#6d3fa0", "#be185d"];
	const URL_HINT = "https://";
	const shell = frameShell();

	let frame: HTMLIFrameElement | undefined = $state();
	let frameDoc = $state.raw<Document | null>(null);
	let editor: MailEditor | null = null;
	let ready = $state(false);
	let failed = $state(false);
	let destroyed = false;
	let loadedVersion = -1;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let changed = false;
	let placeholderText = "";
	let fileInput: HTMLInputElement | undefined = $state();
	let colorsOpen = $state(false);
	let toolbar = $state<ToolbarState>({
		bold: false,
		italic: false,
		underline: false,
		strike: false,
		bulletList: false,
		orderedList: false,
		blockquote: false,
		link: false,
		align: "left",
		size: "normal",
		color: null,
		inPart: false,
	});
	const off = $derived(!ready || toolbar.inPart);

	// Link dialog.
	let linkOpen = $state(false);
	let linkUrl = $state("");
	let linkText = $state("");
	let linkEditing = $state(false);
	let linkNeedsText = $state(false);
	let linkError = $state("");
	let linkInput = $state<HTMLInputElement | null>(null);

	$effect(() => {
		placeholderText = placeholder;
	});

	// The editing surface follows the app's light or dark theme.
	$effect(() => {
		const dark = colorScheme.isDark;
		if (!frameDoc) return;
		applyFrameTheme(frameDoc, frameThemeCss(frameTheme(dark ? "dark" : "light"), frameTheme("light"), dark));
	});

	// A changed address clears the error shown for the previous one.
	$effect(() => {
		void linkUrl;
		linkError = "";
	});

	$effect(() => {
		const el = linkInput;
		if (el && linkOpen) requestAnimationFrame(() => focusTextField(el));
	});

	function scheduleEmit() {
		changed = true;
		clearTimeout(timer);
		timer = setTimeout(emit, 120);
	}

	function emit() {
		clearTimeout(timer);
		if (!editor || !changed) return;
		changed = false;
		onchange(editor.html());
	}

	/** Ctrl+K (Cmd+K on macOS, where Ctrl+K deletes to the end of the line),
	 * on any keyboard layout. Keys typed in the frame never reach the app's
	 * window, so the command palette's Ctrl+K does not see this one. */
	function isLinkKey(e: KeyboardEvent): boolean {
		const mod = IS_MAC ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
		if (!mod || e.altKey || e.shiftKey || e.isComposing) return false;
		return e.key.toLowerCase() === "k" || (e.code === "KeyK" && !/^[a-z]$/i.test(e.key));
	}

	function onFrameKeydown(e: KeyboardEvent) {
		if (isLinkKey(e)) {
			e.preventDefault();
			e.stopPropagation();
			if (!toolbar.inPart) openLink();
			return;
		}
		onkeydown?.(e);
		// A key the compose window took (Ctrl+Enter sends, Ctrl+S saves) is
		// not also handled by the editor (Ctrl+Enter would add a line break).
		if (e.defaultPrevented) e.stopPropagation();
	}

	async function mount() {
		const doc = frame?.contentDocument;
		const root = doc?.getElementById(ROOT_ID);
		if (!doc || !root) return;
		// The frame reloads when it is moved in the page: the editor moves to
		// the new document with the body as it was.
		let body = html;
		if (editor) {
			emit();
			body = editor.html();
			editor.destroy();
			editor = null;
			ready = false;
		}
		frameDoc = doc;
		failed = false;
		try {
			const { MailEditor } = await import("../../editor/mail-editor");
			if (destroyed) return;
			editor = new MailEditor({
				root,
				label: () => label ?? t("editor.body"),
				placeholder: () => placeholderText,
				partLabel: () => t("editor.quotedPart"),
				removePartLabel: () => t("editor.removeQuoted"),
				onChange: scheduleEmit,
				onState: (s) => (toolbar = s),
				onKeydown: onFrameKeydown,
				onFiles: (files) => onfiles?.(files),
				onOpenLink: (href) => void follow(href),
			});
			editor.load(body);
			loadedVersion = version;
			ready = true;
		} catch {
			failed = true;
		}
	}

	$effect(() => {
		// Reload the body when it was replaced from outside (identity, format).
		// Read the props first: `editor` is not reactive.
		const next = { version, html };
		if (ready && editor && next.version !== loadedVersion) {
			clearTimeout(timer);
			changed = false;
			editor.load(next.html);
			loadedVersion = next.version;
		}
	});

	$effect(() => () => {
		destroyed = true;
		try {
			emit();
		} finally {
			editor?.destroy();
			editor = null;
		}
	});

	/** Hands the current body over now, without waiting for the debounce. */
	export function flush() {
		emit();
	}

	export function focus() {
		editor?.focus();
	}

	/** The selected text, for the AI assistant's rewrite. */
	export function selectedText() {
		return editor?.selectedText() ?? null;
	}

	/** Inserts the AI assistant's text at the caret or in place of `range`. */
	export function insertPlainText(text: string, range?: { from: number; to: number }) {
		editor?.insertPlainText(text, range);
	}

	function run(command: ToolbarCommand) {
		editor?.run(command);
	}

	function openLink() {
		if (!editor) return;
		const info = editor.linkInfo();
		linkUrl = info.href.replace(/^mailto:/i, "");
		linkText = "";
		linkEditing = !!info.href;
		linkNeedsText = info.needsText;
		linkError = "";
		linkOpen = true;
	}

	/** Puts the caret back in the text after a dialog or menu closes. The
	 * dialog gives the focus back to the frame once its exit animation ends,
	 * which would leave the frame focused but not the text. */
	function refocus() {
		const f = frame;
		// Only when nothing in the frame has the focus: a click into a kept
		// part (or the text) meanwhile places it where the user wants.
		const go = () => {
			const active = frameDoc?.activeElement;
			if (!active || active === frameDoc?.body) editor?.focus();
		};
		setTimeout(() => editor?.focus(), 0);
		if (!f) return;
		const onFocus = () => {
			f.removeEventListener("focus", onFocus);
			setTimeout(go, 0);
		};
		f.addEventListener("focus", onFocus);
		setTimeout(() => f.removeEventListener("focus", onFocus), 1000);
	}

	function closeLink() {
		linkOpen = false;
		refocus();
	}

	function saveLink(e?: SubmitEvent) {
		e?.preventDefault();
		const href = normalizeLink(linkUrl);
		if (!href) {
			linkError = t("editor.linkInvalid");
			return;
		}
		editor?.setLink(href, linkText);
		closeLink();
	}

	function linkKeydown(e: KeyboardEvent) {
		if (e.key !== "Enter" || e.isComposing) return;
		e.preventDefault();
		if (linkUrl.trim()) saveLink();
	}

	function removeLink() {
		editor?.unsetLink();
		closeLink();
	}

	const marks = $derived([
		{ cmd: "bold" as const, icon: Bold, label: shortcutLabel(t("editor.bold")), on: toolbar.bold },
		{ cmd: "italic" as const, icon: Italic, label: shortcutLabel(t("editor.italic")), on: toolbar.italic },
		{ cmd: "underline" as const, icon: Underline, label: shortcutLabel(t("editor.underline")), on: toolbar.underline },
		{ cmd: "strike" as const, icon: Strikethrough, label: shortcutLabel(t("editor.strike")), on: toolbar.strike },
	]);
	const lists = $derived([
		{ cmd: "bulletList" as const, icon: List, label: t("editor.bullets"), on: toolbar.bulletList as boolean | undefined },
		{ cmd: "orderedList" as const, icon: ListOrdered, label: t("editor.numbers"), on: toolbar.orderedList as boolean | undefined },
		{ cmd: "outdent" as const, icon: IndentDecrease, label: t("editor.outdent"), on: undefined },
		{ cmd: "indent" as const, icon: IndentIncrease, label: t("editor.indent"), on: undefined },
	]);
	const aligns = $derived<{ value: Alignment; icon: typeof AlignLeft; label: string }[]>([
		{ value: "left", icon: AlignLeft, label: t("editor.alignLeft") },
		{ value: "center", icon: AlignCenter, label: t("editor.alignCenter") },
		{ value: "right", icon: AlignRight, label: t("editor.alignRight") },
	]);
	const sizes = $derived<{ value: TextSize; label: string }[]>([
		{ value: "small", label: t("editor.small") },
		{ value: "normal", label: t("editor.normal") },
		{ value: "large", label: t("editor.large") },
		{ value: "huge", label: t("editor.huge") },
	]);
	const headings = $derived<{ value: TextSize; label: string }[]>([
		{ value: "h1", label: t("editor.heading1") },
		{ value: "h2", label: t("editor.heading2") },
	]);
</script>

<div class="lm-editor">
	<div class="lm-editor__bar" role="toolbar" aria-label={t("editor.toolbar")} data-ca-audit-ignore="reimplemented-component: marks, menus, colours and inserts in one bar, not a group of toggles">
		{#each marks as tool (tool.cmd)}
			<Tooltip content={tool.label}>
				{#snippet triggerChild(props)}
					<button {...props} type="button" class="lm-tool" class:lm-tool--on={tool.on} aria-label={tool.label} aria-pressed={tool.on} disabled={off} onmousedown={(e) => e.preventDefault()} onclick={() => run(tool.cmd)}><tool.icon size={15} /></button>
				{/snippet}
			</Tooltip>
		{/each}
		<span class="lm-editor__sep"></span>
		<DropdownMenu side="bottom" align="start">
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-tool" aria-label={t("editor.size")} title={t("editor.size")} disabled={off} onmousedown={(e) => e.preventDefault()}><Type size={15} /></button>
			{/snippet}
			<DropdownMenuRadioGroup value={toolbar.size ?? ""} onValueChange={(v: string) => (editor?.setSize(v as TextSize), refocus())}>
				{#each sizes as s (s.value)}
					<DropdownMenuRadioItem value={s.value} closeOnSelect>{s.label}</DropdownMenuRadioItem>
				{/each}
				<DropdownMenuSeparator />
				{#each headings as s (s.value)}
					<DropdownMenuRadioItem value={s.value} closeOnSelect>{s.label}</DropdownMenuRadioItem>
				{/each}
			</DropdownMenuRadioGroup>
		</DropdownMenu>
		<Popover bind:open={colorsOpen} side="bottom" align="start">
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-tool" aria-label={t("editor.color")} title={t("editor.color")} disabled={off} onmousedown={(e) => e.preventDefault()}><Palette size={15} /></button>
			{/snippet}
			<div class="lm-editor__colors" role="group" aria-label={t("editor.color")}>
				{#each COLORS as c (c)}
					<button
						type="button"
						class="lm-swatch"
						class:lm-swatch--on={toolbar.color === c}
						style:background={c}
						aria-label={c}
						aria-pressed={toolbar.color === c}
						onmousedown={(e) => e.preventDefault()}
						onclick={() => ((colorsOpen = false), editor?.setColor(c))}
					></button>
				{/each}
				<button type="button" class="lm-editor__auto" aria-pressed={!toolbar.color} onmousedown={(e) => e.preventDefault()} onclick={() => ((colorsOpen = false), editor?.setColor(null))}>{t("editor.colorAuto")}</button>
			</div>
		</Popover>
		<span class="lm-editor__sep"></span>
		{#each lists as tool (tool.cmd)}
			<Tooltip content={tool.label}>
				{#snippet triggerChild(props)}
					<button {...props} type="button" class="lm-tool" class:lm-tool--on={tool.on} aria-label={tool.label} aria-pressed={tool.on} disabled={off} onmousedown={(e) => e.preventDefault()} onclick={() => run(tool.cmd)}><tool.icon size={15} /></button>
				{/snippet}
			</Tooltip>
		{/each}
		<Tooltip content={t("editor.quote")}>
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-tool" class:lm-tool--on={toolbar.blockquote} aria-label={t("editor.quote")} aria-pressed={toolbar.blockquote} disabled={off} onmousedown={(e) => e.preventDefault()} onclick={() => run("blockquote")}><Quote size={15} /></button>
			{/snippet}
		</Tooltip>
		<span class="lm-editor__sep lm-editor__sep--wide"></span>
		{#each aligns as tool (tool.value)}
			<Tooltip content={tool.label}>
				{#snippet triggerChild(props)}
					<button
						{...props}
						type="button"
						class="lm-tool lm-tool--wide"
						class:lm-tool--on={toolbar.align === tool.value && tool.value !== "left"}
						aria-label={tool.label}
						aria-pressed={toolbar.align === tool.value}
						disabled={off}
						onmousedown={(e) => e.preventDefault()}
						onclick={() => editor?.setAlign(tool.value)}><tool.icon size={15} /></button
					>
				{/snippet}
			</Tooltip>
		{/each}
		<span class="lm-editor__sep"></span>
		<Tooltip content={shortcutLabel(t("editor.linkKey"))}>
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-tool" class:lm-tool--on={toolbar.link} aria-label={shortcutLabel(t("editor.linkKey"))} aria-pressed={toolbar.link} disabled={off} onmousedown={(e) => e.preventDefault()} onclick={openLink}><Link size={15} /></button>
			{/snippet}
		</Tooltip>
		<Tooltip content={t("editor.image")}>
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-tool" aria-label={t("editor.image")} disabled={off} onmousedown={(e) => e.preventDefault()} onclick={() => fileInput?.click()}><Image size={15} /></button>
			{/snippet}
		</Tooltip>
		<Tooltip content={t("editor.clear")}>
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-tool" aria-label={t("editor.clear")} disabled={off} onmousedown={(e) => e.preventDefault()} onclick={() => run("clear")}><RemoveFormatting size={15} /></button>
			{/snippet}
		</Tooltip>
		<input
			bind:this={fileInput}
			type="file"
			accept="image/*"
			multiple
			hidden
			onchange={(e) => {
				const input = e.currentTarget as HTMLInputElement;
				void editor?.insertImages(Array.from(input.files ?? []));
				input.value = "";
			}}
		/>
	</div>
	{#if failed}
		<div class="lm-editor__failed" role="alert" style:min-height="{minHeight}px">
			<span>{t("editor.loadFailed")}</span>
			<Button variant="outlined" size="sm" onclick={mount}>{t("action.retry")}</Button>
		</div>
	{/if}
	<iframe bind:this={frame} class="lm-editor__frame" class:lm-editor__frame--hidden={failed} title={label ?? t("editor.body")} srcdoc={shell} sandbox={frameSandbox()} style:min-height="{minHeight}px" onload={mount}></iframe>
</div>

<Dialog open={linkOpen} title={linkEditing ? t("editor.editLink") : t("editor.link")} size="sm" onOpenChange={(o) => !o && closeLink()}>
	<!-- Two text fields block implicit submission, so each field handles Enter. -->
	<form id="lm-link" onsubmit={saveLink}>
		<Stack gap="5">
			<TextField label={t("editor.linkUrl")} placeholder={URL_HINT} bind:value={linkUrl} bind:ref={linkInput} error={linkError} onkeydown={linkKeydown} />
			{#if linkNeedsText}
				<TextField label={t("editor.linkText")} bind:value={linkText} onkeydown={linkKeydown} />
			{/if}
		</Stack>
	</form>
	{#snippet actions()}
		<Flex gap="2" justify="between">
			<div>
				{#if linkEditing}
					<Button variant="ghost" tone="danger" onclick={removeLink}>{t("editor.removeLink")}</Button>
					<Button variant="ghost" tone="neutral" disabled={!linkUrl.trim()} onclick={() => void follow(linkUrl)}>{t("link.open")}</Button>
				{/if}
			</div>
			<Flex gap="2">
				<Button variant="ghost" onclick={closeLink}>{t("action.cancel")}</Button>
				<Button variant="filled" disabled={!linkUrl.trim()} onclick={() => saveLink()}>{linkEditing ? t("action.save") : t("editor.insert")}</Button>
			</Flex>
		</Flex>
	{/snippet}
</Dialog>

<style>
	.lm-editor {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
		border: 1px solid var(--ca-edge-boundary);
	}
	.lm-editor__bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 1px;
		padding: var(--ca-space-1) var(--ca-space-1-5);
		border-bottom: 1px solid var(--ca-edge-separator);
		background: var(--ca-surface-sunken);
	}
	.lm-tool {
		width: var(--lm-tool-wide);
		height: var(--lm-tool);
		display: grid;
		place-items: center;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-tool:hover:not(:disabled) {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-tool:disabled {
		opacity: 0.45;
		cursor: default;
	}
	.lm-tool--on {
		background: var(--lm-row-open);
		color: var(--ca-text-primary);
	}
	.lm-editor__sep {
		width: 1px;
		height: var(--lm-separator-h);
		margin: 0 var(--ca-space-1-5);
		background: var(--ca-outline-subtle);
	}
	@media (max-width: 599.98px) {
		.lm-tool--wide,
		.lm-editor__sep--wide {
			display: none;
		}
	}
	.lm-editor__frame {
		flex: 1;
		width: 100%;
		border: 0;
		background: var(--ca-surface-raised);
	}
	.lm-editor__frame--hidden {
		display: none;
	}
	.lm-editor__failed {
		flex: 1;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: var(--ca-space-3-5);
		color: var(--ca-text-secondary);
	}
	.lm-editor__colors {
		display: grid;
		grid-template-columns: repeat(5, var(--lm-swatch));
		gap: var(--ca-space-2);
	}
	.lm-swatch {
		width: var(--lm-swatch);
		height: var(--lm-swatch);
		border: 1px solid var(--ca-edge-boundary);
		cursor: pointer;
	}
	.lm-swatch--on {
		outline: var(--lm-stroke) solid var(--ca-text-primary);
		outline-offset: 1px;
	}
	.lm-editor__auto {
		grid-column: 1 / -1;
		padding: var(--ca-space-1-5) var(--ca-space-2);
		border: 1px solid var(--lm-edge-frame);
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		font-size: var(--ca-font-size-button);
		cursor: pointer;
	}
	.lm-editor__auto:hover {
		background: var(--lm-row-hover);
	}
</style>
