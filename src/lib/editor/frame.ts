/**
 * The document the editor lives in: a frame of its own, so quoted mail and
 * pasted content keep their look without restyling the app (and the app's
 * styles do not restyle them), with a Content-Security-Policy that lets
 * nothing run or load except images. Its colours come from `frameTheme`.
 */
import type { FrameTheme } from "../frame-theme";

export const ROOT_ID = "lm-root";
const THEME_ID = "lm-theme";

/** The frame's document, before the editor is mounted in it. */
export function frameShell(): string {
	return `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data: cid: https: http:; style-src 'unsafe-inline'"><meta name="referrer" content="no-referrer"><style>${BASE}</style><style id="${THEME_ID}"></style></head><body><div id="${ROOT_ID}"></div></body></html>`;
}

// Layout that does not depend on the theme (ProseMirror's own rules, which
// Tiptap would add to the app's document, included).
const BASE = `
html,body{margin:0;height:100%}
#${ROOT_ID}{min-height:100%;display:flex;flex-direction:column}
.ProseMirror{flex:1;outline:none;overflow-wrap:break-word;word-wrap:break-word;white-space:pre-wrap;white-space:break-spaces;font-variant-ligatures:none}
.ProseMirror [contenteditable="false"]{white-space:normal}
.ProseMirror-hideselection *::selection{background:transparent}
.ProseMirror-hideselection *{caret-color:transparent}
.ProseMirror-gapcursor{display:none;pointer-events:none;position:absolute;margin:0}
.ProseMirror-gapcursor:after{content:"";display:block;position:absolute;top:-2px;width:20px;border-top:1px solid currentColor;animation:lm-blink 1.1s steps(2,start) infinite}
.ProseMirror-focused .ProseMirror-gapcursor{display:block}
@keyframes lm-blink{to{visibility:hidden}}
img.ProseMirror-separator{display:inline!important;border:none!important;margin:0!important;width:0!important;height:0!important}
img{max-width:100%;height:auto}
p{margin:0 0 .6em}
li>p{margin:0}
h1,h2,h3{margin:.4em 0 .5em;line-height:1.25}
.lm-raw{position:relative;margin:0 0 .6em}
.lm-raw__body{white-space:normal;outline:none}
.lm-raw__remove{position:absolute;top:0;right:0;display:none;width:1.6em;height:1.6em;padding:0;border:0;font:inherit;line-height:1;cursor:pointer}
.lm-raw:hover>.lm-raw__remove,.lm-raw:focus-within>.lm-raw__remove,.lm-raw.ProseMirror-selectednode>.lm-raw__remove{display:block}
.lm-raw__remove:focus-visible{display:block}
`;

/** Colours and type of the editing surface. Mail it did not write (kept
 * parts) stays on white paper in the dark theme, as it was designed for it. */
export function frameThemeCss(theme: FrameTheme, paper: FrameTheme, dark: boolean): string {
	const [padY, padX] = theme.pad.compact;
	const surface = dark ? theme.surface : "white";
	return `
html{background:${surface};color:${theme.text};color-scheme:${dark ? "dark" : "light"}}
body{font:${theme.font}/1.55 ${theme.family}}
.ProseMirror{padding:${padY} ${padX}}
.ProseMirror p.is-editor-empty:first-child::before{content:attr(data-placeholder);float:left;height:0;color:${theme.hint};pointer-events:none}
blockquote{margin:0 0 0 .8ex;padding-left:1ex;border-left:${theme.stroke} solid ${theme.quote}}
a{color:${theme.link}}
.lm-signature{color:${theme.muted}}
img.ProseMirror-selectednode{outline:${theme.stroke} solid ${theme.link}}
.lm-raw{outline:1px dashed transparent;outline-offset:2px${dark ? `;background:white;color:${paper.text};padding:${theme.stroke}` : ""}}
.lm-raw:hover,.lm-raw:focus-within{outline-color:${theme.quote}}
.lm-raw.ProseMirror-selectednode{outline:${theme.stroke} solid ${theme.link}}
.lm-raw a{color:${paper.link}}
.lm-raw blockquote[type=cite]{border-left-color:${paper.quote}}
.lm-raw__remove{background:${surface};color:${theme.muted}}
.lm-raw__remove:hover{color:${theme.text}}
.lm-raw__remove:focus-visible{outline:${theme.stroke} solid ${theme.link}}
`;
}

/** Writes the theme into the frame's document. */
export function applyFrameTheme(doc: Document, css: string) {
	const style = doc.getElementById(THEME_ID);
	if (style && style.textContent !== css) style.textContent = css;
}
