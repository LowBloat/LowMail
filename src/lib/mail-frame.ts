/**
 * The frames that show and edit mail. Mail is written by strangers: it goes
 * in a sandboxed frame whose Content-Security-Policy, read before any of it,
 * lets nothing run.
 */

/** WebKit: the app on macOS, Linux and iOS, and Safari. */
function isWebKit(userAgent: string): boolean {
	return /AppleWebKit/.test(userAgent) && !/Chrom(e|ium)\//.test(userAgent);
}

/**
 * The `sandbox` attribute of a frame with mail in it. The page listens to
 * clicks and keys inside the frame; WebKit does not call those listeners
 * unless the frame itself may run scripts
 * (https://bugs.webkit.org/show_bug.cgi?id=218086), so there the frame gets
 * the permission and its policy (`frameHead`) alone keeps scripts, inline
 * handlers and `javascript:` addresses from running.
 */
export function frameSandbox(userAgent = navigator.userAgent): string {
	return isWebKit(userAgent) ? "allow-same-origin allow-scripts" : "allow-same-origin";
}

/** The first tags of the frame's `<head>`: its policy, with the `sources` it
 * may load from (images, styles, fonts). Nothing may come before them. */
export function frameHead(sources: string): string {
	const policy = `default-src 'none'; script-src 'none'; object-src 'none'; frame-src 'none'; base-uri 'none'; form-action 'none'; ${sources}`;
	return `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="${policy}"><meta name="referrer" content="no-referrer">`;
}
