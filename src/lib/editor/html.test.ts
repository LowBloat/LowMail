// The DOM first: the modules below are evaluated after it exists.
import "./test-dom";
import { describe, expect, test } from "bun:test";
import { getHTMLFromFragment, getSchema } from "@tiptap/core";
import { DOMParser as PMParser } from "@tiptap/pm/model";
import * as htmlModule from "./html";
import * as schemaModule from "./schema";

const html = async () => htmlModule;
const schema = async () => schemaModule;

/** Loads mail HTML into the editor's schema and writes it back for sending. */
async function roundTrip(input: string): Promise<string> {
	const { prepareForEditor, finishForMail } = await html();
	const { mailExtensions } = await schema();
	const s = getSchema(mailExtensions());
	const holder = new DOMParser().parseFromString(`<body>${prepareForEditor(input)}</body>`, "text/html").body;
	const doc = PMParser.fromSchema(s).parse(holder as unknown as HTMLElement);
	return finishForMail(getHTMLFromFragment(doc.content, s));
}

describe("links and images", () => {
	test("normalizes typed link addresses", async () => {
		const { normalizeLink } = await html();
		expect(normalizeLink("lowmail.test/docs")).toBe("https://lowmail.test/docs");
		expect(normalizeLink("http://x.test")).toBe("http://x.test");
		expect(normalizeLink("ana@lowmail.test")).toBe("mailto:ana@lowmail.test");
		expect(normalizeLink("mailto:ana@lowmail.test")).toBe("mailto:ana@lowmail.test");
		expect(normalizeLink("tel:+5511999990000")).toBe("tel:+5511999990000");
		expect(normalizeLink("localhost:8080/x")).toBe("https://localhost:8080/x");
		expect(normalizeLink("javascript:alert(1)")).toBeNull();
		expect(normalizeLink("data:text/html,x")).toBeNull();
		expect(normalizeLink("two words")).toBeNull();
		expect(normalizeLink("  ")).toBeNull();
	});

	test("reads colours as the palette writes them", async () => {
		const { hexColor } = await html();
		expect(hexColor("rgb(180, 35, 24)")).toBe("#b42318");
		expect(hexColor("rgba(0,0,0,1)")).toBe("#000000");
		expect(hexColor("#B42318")).toBe("#b42318");
		expect(hexColor("rgba(0, 0, 0, 0.5)")).toBe("rgba(0, 0, 0, 0.5)");
		expect(hexColor("")).toBeNull();
		expect(hexColor(undefined)).toBeNull();
	});

	test("accepts the image sources a message can carry", async () => {
		const { isSafeImageSrc } = await html();
		expect(isSafeImageSrc("data:image/png;base64,iVBORw0KGgo=")).toBe(true);
		expect(isSafeImageSrc("cid:part1.abc@lowmail.test")).toBe(true);
		expect(isSafeImageSrc("https://lowmail.test/a.png")).toBe(true);
		expect(isSafeImageSrc("blob:https://lowmail.test/1234")).toBe(false);
		expect(isSafeImageSrc("file:///C:/Users/a.png")).toBe(false);
		expect(isSafeImageSrc("data:text/html;base64,PHNjcmlwdD4=")).toBe(false);
		expect(isSafeImageSrc("javascript:alert(1)")).toBe(false);
	});
});

describe("pasted HTML", () => {
	test("drops scripts, styles, frames, forms and event handlers", async () => {
		const { cleanPastedHtml } = await html();
		const out = cleanPastedHtml(
			`<html><head><style>p{color:red}</style></head><body><!--StartFragment--><p onclick="steal()" style="color: red">Olá <b onmouseover="x()">mundo</b></p><script>alert(1)</script><style>b{}</style><iframe src="https://evil.test"></iframe><form action="https://evil.test"><input name="p"></form><a href="javascript:alert(1)">link</a><a href="https://lowmail.test">ok</a><img src="blob:https://x/1"><img src="https://lowmail.test/i.png" onerror="x()"><!--EndFragment--></body></html>`,
		);
		expect(out).not.toContain("script");
		expect(out).not.toContain("<style");
		expect(out).not.toContain("iframe");
		expect(out).not.toContain("form");
		expect(out).not.toContain("onclick");
		expect(out).not.toContain("onmouseover");
		expect(out).not.toContain("onerror");
		expect(out).not.toContain("javascript:");
		expect(out).not.toContain("blob:");
		expect(out).not.toContain("<!--");
		expect(out).toContain('<a href="https://lowmail.test">ok</a>');
		expect(out).toContain('<img src="https://lowmail.test/i.png">');
		expect(out).toContain("<b>mundo</b>");
	});

	test("keeps pasted data: images, which become inline parts", async () => {
		const { cleanPastedHtml } = await html();
		const out = cleanPastedHtml(`<p><img src="data:image/png;base64,iVBORw0KGgo=" alt=""></p>`);
		expect(out).toContain('src="data:image/png;base64,iVBORw0KGgo="');
	});

	test("the schema keeps only what it knows", async () => {
		const { cleanPastedHtml } = await html();
		const { mailExtensions } = await schema();
		const s = getSchema(mailExtensions());
		const holder = new DOMParser().parseFromString(
			`<body>${cleanPastedHtml(`<table class="x"><tr><td style="background:red">cell <b>bold</b></td></tr></table><p class="MsoNormal" data-x="1">Word</p>`)}</body>`,
			"text/html",
		).body;
		const out = getHTMLFromFragment(PMParser.fromSchema(s).parseSlice(holder as unknown as HTMLElement).content, s);
		expect(out).not.toContain("table");
		expect(out).not.toContain("class=");
		expect(out).not.toContain("background");
		expect(out).toContain("<strong>bold</strong>");
		expect(out).toContain("<p>Word</p>");
	});
});

describe("mail in and out of the editor", () => {
	test("what LowMail writes is edited, not kept aside", async () => {
		const { prepareForEditor, RAW_ATTR } = await html();
		const own = `<p>Olá <strong>Ana</strong>, <em>tudo</em> <u>bem</u>? <s>não</s></p><p style="text-align: center;">centro</p><p style="margin-left: 80px;">recuo</p><ul><li><p>um</p></li><li>dois</li></ul><ol start="3"><li>três</li></ol><blockquote><p>citação</p></blockquote><h2>Título</h2><p><span style="color: #b42318; font-size: 24px">cor</span> <a href="https://lowmail.test">link</a> <img src="data:image/png;base64,iVBORw0KGgo=" alt=""></p>`;
		expect(prepareForEditor(own)).not.toContain(RAW_ATTR);
	});

	test("keeps quoted mail it cannot edit as it is", async () => {
		const { prepareForEditor, RAW_ATTR } = await html();
		const quoted = `<div class="lm-quote-header">Em 1 de jan., Ana escreveu:</div><blockquote type="cite" style="margin:0 0 0 .8ex"><table width="600"><tr><td style="font-family: Georgia">Oi</td></tr></table></blockquote><p><br></p>`;
		const out = prepareForEditor(quoted);
		expect(out).toContain(`<div class="lm-quote-header">`);
		expect(out).toContain(`<div ${RAW_ATTR}=""><blockquote type="cite"`);
		expect(out.endsWith("<p></p>")).toBe(true);
	});

	test("groups neighbouring parts it cannot edit", async () => {
		const { prepareForEditor, RAW_ATTR } = await html();
		const out = prepareForEditor(`<p>meu texto</p><div dir="ltr">a</div>\n<table><tr><td>b</td></tr></table><p>fim</p>`);
		expect(out.split(RAW_ATTR).length - 1).toBe(1);
		expect(out).toContain(`<div ${RAW_ATTR}=""><div dir="ltr">a</div>\n<table>`);
		expect(out.startsWith("<p>meu texto</p>")).toBe(true);
	});

	test("round trip keeps LowMail's own formatting", async () => {
		const own = `<p>Olá <strong>Ana</strong>, <em>tudo</em> <u>bem</u>? <s>não</s></p><p style="text-align: center;">centro</p><p style="margin-left: 80px;">recuo</p><ul><li>um</li><li>dois</li></ul><blockquote><p>citação</p></blockquote><h2>Título</h2><p><span style="color: #b42318">cor</span> <a href="https://lowmail.test">link</a></p><p><br></p>`;
		const out = await roundTrip(own);
		expect(out).toContain("<strong>Ana</strong>");
		expect(out).toContain("<em>tudo</em>");
		expect(out).toContain("<u>bem</u>");
		expect(out).toContain("<s>não</s>");
		expect(out).toContain('<p style="text-align: center;">centro</p>');
		expect(out).toContain('<p style="margin-left: 80px;">recuo</p>');
		expect(out).toContain("<ul><li>um</li><li>dois</li></ul>");
		// Quotes made with the toolbar get the look recipients see.
		expect(out).toContain(`<blockquote style="${(await html()).QUOTE_STYLE}"><p>citação</p></blockquote>`);
		expect(out).toContain("<h2>Título</h2>");
		expect(out).toContain('<span style="color: #b42318;">cor</span>');
		expect(out).toContain('<a href="https://lowmail.test">link</a>');
		expect(out.endsWith("<p><br></p>")).toBe(true);
		expect(out).not.toContain("class=");
		// Stable: a reopened draft comes back the same (the test DOM rewrites
		// style attributes in its own way; browsers keep them as written).
		const again = await roundTrip(out);
		const anyQuoteStyle = (s: string) => s.replace(/<blockquote style="[^"]*">/g, "<blockquote>");
		expect(anyQuoteStyle(again)).toBe(anyQuoteStyle(out));
		expect(again).toMatch(/<blockquote style="[^"]*border-left[^"]*"><p>citação/);
	});

	test("round trip keeps quoted mail byte for byte", async () => {
		const original = `<table width="600" style="border-collapse:collapse"><tbody><tr><td style="font-family: Georgia; color: #333">Oi <span class="x">Fábio</span></td></tr></tbody></table>\n<p class="MsoNormal">tchau</p>`;
		const reply = `<p><br></p><div class="lm-quote-header">Em 1 de jan., Ana escreveu:</div><blockquote type="cite" style="margin:0 0 0 .8ex;border-left:2px solid #a9b1a5;padding-left:1ex">${original}</blockquote>`;
		const out = await roundTrip(reply);
		expect(out).toContain(original);
		expect(out).toContain(`<blockquote type="cite" style="margin:0 0 0 .8ex;border-left:2px solid #a9b1a5;padding-left:1ex">`);
		expect(out).toContain(`<div class="lm-quote-header">Em 1 de jan., Ana escreveu:</div>`);
		expect(out).not.toContain("data-lm-raw");
		expect(await roundTrip(out)).toBe(out);
	});

	test("a simple quoted message stays editable with its attributes", async () => {
		const reply = `<div class="lm-quote-header">Ana escreveu:</div><blockquote type="cite" style="margin:0 0 0 .8ex"><p>Oi <b>Fábio</b></p></blockquote><p><br></p>`;
		const { prepareForEditor } = await html();
		expect(prepareForEditor(reply)).not.toContain("data-lm-raw");
		const out = await roundTrip(reply);
		// The style is kept (as the browser writes it).
		expect(out).toContain(`<blockquote type="cite" style="margin: 0px 0px 0px 0.8ex;"><p>Oi <strong>Fábio</strong></p></blockquote>`);
	});

	test("forwarded mail keeps its header and the original", async () => {
		const fwd = `<p><br></p><p><br></p><div class="lm-forward">---------- Mensagem encaminhada ----------<br><b>De:</b> Ana &lt;ana@lowmail.test&gt;<br><b>Assunto:</b> Oi<br><br></div><div class="lm-plain" style="white-space: pre-wrap">linha 1\n\nlinha 3</div>`;
		const out = await roundTrip(fwd);
		expect(out).toContain(`<div class="lm-forward">---------- Mensagem encaminhada ----------<br><strong>De:</strong> Ana &lt;ana@lowmail.test&gt;<br><strong>Assunto:</strong> Oi<br><br></div>`);
		expect(out).toContain(`<div class="lm-plain" style="white-space: pre-wrap">linha 1\n\nlinha 3</div>`);
		expect(out.startsWith("<p><br></p><p><br></p>")).toBe(true);
		expect(await roundTrip(out)).toBe(out);
	});

	test("keeps cid: and data: images where they are", async () => {
		const body = `<p>logo <img src="cid:logo.123@lowmail.test" alt="logo"> e <img src="data:image/png;base64,iVBORw0KGgo=" alt=""></p>`;
		const out = await roundTrip(body);
		expect(out).toContain('<img src="cid:logo.123@lowmail.test" alt="logo">');
		expect(out).toContain('<img src="data:image/png;base64,iVBORw0KGgo=" alt="">');
		const kept = `<table><tbody><tr><td><img src="cid:a@b" width="10" style="display:block"></td></tr></tbody></table>`;
		expect(await roundTrip(kept)).toBe(kept);
	});

	test("older drafts: fonts become styles, trailing breaks are kept", async () => {
		const out = await roundTrip(`<p><font color="#1f5fa8" size="5">azul</font></p><p>a<br><br></p>`);
		expect(out).toContain('<span style="color: #1f5fa8; font-size: 24px;">azul</span>');
		expect(out).toContain("<p>a<br><br></p>");
	});

	test("plain text turned into HTML is one editable paragraph", async () => {
		const out = await roundTrip("linha 1<br>linha 2<br><br>linha 4");
		expect(out).toBe("<p>linha 1<br>linha 2<br><br>linha 4</p>");
	});

	test("live edits of kept parts replace them in order", async () => {
		const { fillRawParts, finishForMail } = await html();
		const editor = `<p>a</p><div data-lm-raw=""><table></table></div><p>b</p><div data-lm-raw=""><i>old</i></div>`;
		expect(finishForMail(fillRawParts(editor, ["<div>one</div>", "<i>new</i>"]))).toBe("<p>a</p><div>one</div><p>b</p><i>new</i>");
	});
});

describe("plain text to HTML", () => {
	const sigText = "\n-- \nFábio\nLowMail";
	const sigHtml = '<div class="lm-signature"><p>-- <br>Fábio</p><p>LowMail</p></div>';

	test("keeps the lines, escaped, as one paragraph", async () => {
		const { plainToHtml } = await html();
		expect(plainToHtml("a < b\n\n> citado & mais")).toBe("a &lt; b<br><br>&gt; citado &amp; mais");
		// Without the sender's signature in the text, nothing is taken for it.
		expect(plainToHtml("oi\n-- \nOutro", sigText, sigHtml)).toBe("oi<br>-- <br>Outro");
	});

	test("the signature becomes the signature block again", async () => {
		const { plainToHtml } = await html();
		expect(plainToHtml(`Oi\n${sigText}`, sigText, sigHtml)).toBe(`<p>Oi</p><p><br></p>${sigHtml}`);
		expect(plainToHtml(`Oi\n${sigText}\n\n> citado`, sigText, sigHtml)).toBe(`<p>Oi</p><p><br></p>${sigHtml}<p><br></p><p>&gt; citado</p>`);
		expect(plainToHtml(`> citado\n${sigText}`, sigText, sigHtml)).toBe(`<p>&gt; citado</p><p><br></p>${sigHtml}`);
	});

	test("and is found in the editor", async () => {
		const { plainToHtml } = await html();
		const out = await roundTrip(plainToHtml(`Oi\n${sigText}`, sigText, sigHtml));
		expect(out).toBe(`<p>Oi</p><p><br></p>${sigHtml}`);
	});
});

describe("signature", () => {
	test("the separator opens the first paragraph", async () => {
		const { signatureBlock } = await html();
		expect(signatureBlock("<p>Fábio</p><p><b>LowMail</b></p>")).toBe('<div class="lm-signature"><p>-- <br>Fábio</p><p><b>LowMail</b></p></div>');
		expect(signatureBlock("Fábio<br>LowMail")).toBe('<div class="lm-signature">-- <br>Fábio<br>LowMail</div>');
		expect(signatureBlock("  ")).toBe("");
		expect(signatureBlock(null)).toBe("");
	});

	test("survives the editor and can be found again", async () => {
		const { signatureBlock } = await html();
		const out = await roundTrip(`<p><br></p>${signatureBlock("<p>Fábio</p>")}`);
		expect(out).toBe('<p><br></p><div class="lm-signature"><p>-- <br>Fábio</p></div>');
		const doc = new DOMParser().parseFromString(out, "text/html");
		expect(doc.querySelector(".lm-signature")?.textContent).toBe("-- Fábio");
	});

	test("a signature the schema cannot hold is kept whole", async () => {
		const { signatureBlock, prepareForEditor } = await html();
		const sig = signatureBlock(`<table><tbody><tr><td><img src="https://lowmail.test/logo.png"></td><td>Fábio</td></tr></tbody></table>`);
		expect(prepareForEditor(sig)).toContain(`<div data-lm-raw=""><div class="lm-signature">`);
		expect(await roundTrip(sig)).toBe(sig);
	});
});
