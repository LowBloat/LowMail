/**
 * Hands a message to the demo mail server's SMTP port, as any sender: the
 * webmail can only send from the account's own addresses, and some tests
 * need mail from strangers.
 */
import { connect } from "node:net";

const port = Number(process.env.E2E_SMTP_PORT ?? "11025");

/** Sends `raw` (CRLF lines, headers included) to `to`, signed in as `user`. */
export function deliver(user: { email: string; password: string }, from: string, to: string, raw: string): Promise<void> {
	const auth = Buffer.from(`\u0000${user.email}\u0000${user.password}`).toString("base64");
	const body = raw.replace(/\r?\n/g, "\r\n").replace(/^\./gm, "..");
	const steps = ["EHLO e2e.test", `AUTH PLAIN ${auth}`, `MAIL FROM:<${from}>`, `RCPT TO:<${to}>`, "DATA", `${body}\r\n.`, "QUIT"];
	return new Promise((resolve, reject) => {
		const socket = connect(port, "127.0.0.1");
		let buffer = "";
		let step = -1;
		socket.setEncoding("utf8");
		socket.on("error", reject);
		socket.on("data", (chunk: string) => {
			buffer += chunk;
			// A reply ends with a line "NNN text" (no dash after the code).
			const lines = buffer.split("\r\n");
			const last = lines.length > 1 ? lines[lines.length - 2] : "";
			if (!/^\d{3} /.test(last)) return;
			buffer = "";
			const code = Number(last.slice(0, 3));
			if (code >= 400) {
				socket.destroy();
				reject(new Error(`SMTP refused "${steps[step] ?? "greeting"}": ${last}`));
				return;
			}
			step += 1;
			if (step < steps.length) socket.write(`${steps[step]}\r\n`);
			else socket.end();
		});
		socket.on("close", () => (step >= steps.length - 1 ? resolve() : reject(new Error("SMTP connection closed early"))));
	});
}

/** A plain text message from `from` ("Name <address>"). */
export function plainMail(from: string, to: string, subject: string, text: string): string {
	const id = `${Date.now().toString(36)}.${Math.floor(Math.random() * 1e6)}@e2e.test`;
	return [
		`From: ${from}`,
		`To: ${to}`,
		`Subject: ${subject}`,
		`Message-ID: <${id}>`,
		`Date: ${new Date().toUTCString().replace("GMT", "+0000")}`,
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"",
		text,
	].join("\r\n");
}
