<script lang="ts">
	/**
	 * Shows a sanitized message body in a sandboxed frame: no scripts, its own
	 * Content-Security-Policy (remote images only when allowed), links opened
	 * outside the app, height following the content.
	 */
	import { frameTheme } from "../../frame-theme";
	import { clickedLink } from "../../links";
	import { frameHead, frameSandbox } from "../../mail-frame";
	import { follow } from "../../open-link";

	let { html, remote = false, title, dark = false }: { html: string; remote?: boolean; title: string; dark?: boolean } = $props();

	let frame: HTMLIFrameElement | undefined = $state();
	let height = $state(120);
	let observer: ResizeObserver | null = null;
	/** The document the listeners below are on. */
	let wired: Document | null = null;
	let search = 0;

	const plainOnly = $derived(/^<div class="lm-plain"/.test(html.trim()));
	const darkText = $derived(dark && plainOnly);

	const doc = $derived.by(() => {
		const remoteSrc = remote ? " https: http:" : "";
		const sources = `img-src data: cid:${remoteSrc}; style-src 'unsafe-inline'${remoteSrc}; font-src data:${remoteSrc}; media-src data:`;
		// HTML mail is designed for white paper; plain text follows the app.
		const theme = frameTheme(darkText ? "dark" : "light");
		const colors = `color:${theme.text};background:${darkText ? theme.surface : "white"}`;
		const [padY, padX] = theme.pad.roomy;
		// The frame is as tall as the message: one as tall as its frame (100 %,
		// and its margins) would grow without an end.
		return `${frameHead(sources)}<meta http-equiv="x-dns-prefetch-control" content="off"><style>
html{${colors}}
:root{height:auto!important;min-height:0!important}
body{margin:0;padding:${padY} ${padX};font:${theme.font}/1.55 ${theme.family};overflow-wrap:break-word;${colors}}
img{max-width:100%;height:auto}
pre{white-space:pre-wrap}
a{color:${theme.link}}
a[data-lm-link-host]{text-decoration:underline wavy}
blockquote[type=cite]{margin:0 0 0 .8ex;padding-left:1ex;border-left:${theme.stroke} solid ${theme.quote}}
.lm-plain{white-space:pre-wrap}
.lm-plain blockquote[type=cite]{color:${theme.muted}}
</style></head><body>${html}</body></html>`;
	});

	function fit() {
		const d = frame?.contentDocument;
		if (!d?.documentElement) return;
		height = Math.max(60, Math.ceil(d.documentElement.scrollHeight));
	}

	/** Takes over a new document of the frame, once. */
	function wire(d: Document) {
		if (d === wired) return;
		wired = d;
		fit();
		observer?.disconnect();
		observer = new ResizeObserver(() => fit());
		observer.observe(d.documentElement);
		for (const img of Array.from(d.images)) img.addEventListener("load", fit, { once: true });
		// Show where links really go (phishing links hide behind other text).
		// The mail's own titles could show another address, so they give way,
		// on the link and on anything inside it.
		for (const a of Array.from(d.querySelectorAll<HTMLAnchorElement>("a[href]"))) {
			a.title = a.getAttribute("href") ?? "";
			for (const inner of Array.from(a.querySelectorAll("[title]"))) inner.removeAttribute("title");
		}
		const onClick = (e: MouseEvent) => {
			const a = clickedLink(e);
			if (!a) return;
			e.preventDefault();
			void follow(a.getAttribute("href") ?? "", {
				shownHost: a.getAttribute("data-lm-link-host"),
				anchor: (id) => (d.getElementById(id) ?? d.getElementsByName(id)[0])?.scrollIntoView(),
			});
		};
		d.addEventListener("click", onClick);
		// The middle button.
		d.addEventListener("auxclick", onClick);
	}

	// The frame's `load` event waits for every image, a slow or dead one
	// included: links work as soon as the message is on the screen.
	$effect(() => {
		void doc;
		const look = () => {
			const d = frame?.contentDocument;
			if (d && d !== wired && d.URL === "about:srcdoc" && d.readyState !== "loading") wire(d);
			else search = requestAnimationFrame(look);
		};
		look();
		return () => cancelAnimationFrame(search);
	});

	function onLoad() {
		cancelAnimationFrame(search);
		const d = frame?.contentDocument;
		if (!d) return;
		wire(d);
		fit();
	}

	$effect(() => () => observer?.disconnect());
</script>

<iframe
	bind:this={frame}
	class="lm-frame"
	{title}
	srcdoc={doc}
	sandbox={frameSandbox()}
	referrerpolicy="no-referrer"
	style:height="{height}px"
	onload={onLoad}
></iframe>

<style>
	.lm-frame {
		display: block;
		width: 100%;
		border: 0;
		background: var(--lm-paper);
	}
</style>
