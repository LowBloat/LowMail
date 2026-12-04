/**
 * The optional AI assistant (crates/lowmail-core/src/ai): its settings and
 * the requests the user starts. A request streams through a long poll
 * (`ai.start`, then `ai.poll` until done) that works the same on the web
 * and on the desktop. The answer is only ever shown as text, inserted into
 * the editor or put in the search box for the user to review: nothing the
 * model writes acts by itself.
 */
import { call } from "../api";
import type { AiPoll, AiProvider, AiTask, AiView } from "../ai";
import { errorDetail, errorText, t } from "../i18n/index.svelte";
import { app } from "./app.svelte";

export interface AiSettingsInput {
	enabled: boolean;
	provider: AiProvider;
	model: string;
	baseUrl: string;
}

/** An error of the assistant in words: the provider's problems are named
 * as such, not as the mail server's. */
export function aiErrorText(e: unknown): string {
	const kind = e && typeof e === "object" && "kind" in e ? (e as { kind: string }).kind : "";
	if (kind === "network") return t("ai.error.network");
	if (kind === "server") return t("ai.error.server");
	return errorText(e);
}

/** One request: its text so far, and how it ended. */
export class AiRun {
	text = $state("");
	done = $state(false);
	error = $state<string | null>(null);
	detail = $state<string | null>(null);
	/** The answer stopped at a length limit. */
	cut = $state(false);
	/** Part of the mail was left out (too long). */
	inputCut = $state(false);
	/** Settles when the request ends (done, failed or stopped). */
	finished: Promise<void> = Promise.resolve();
	private id: string | null = null;
	private stopped = false;

	constructor(readonly task: AiTask) {}

	get running() {
		return !this.done;
	}

	async start() {
		try {
			const { id } = await call<{ id: string }>("ai.start", this.task);
			this.id = id;
			let offset = 0;
			while (!this.stopped) {
				const p = await call<AiPoll>("ai.poll", { id, offset });
				if (this.stopped) break;
				this.text += p.text;
				offset = p.next;
				this.cut = p.cut;
				this.inputCut = p.inputCut;
				if (p.done) {
					if (p.error) this.fail(p.error);
					break;
				}
			}
		} catch (e) {
			if (!this.stopped) this.fail(e);
		} finally {
			this.done = true;
		}
	}

	private fail(e: unknown) {
		this.error = aiErrorText(e);
		this.detail = errorDetail(e) ?? null;
	}

	/** Stops the request (the provider stops writing too). */
	cancel() {
		if (this.stopped) return;
		this.stopped = true;
		this.done = true;
		if (this.id) void call("ai.cancel", { id: this.id }).catch(() => {});
	}
}

class AiState {
	view = $state<AiView | null>(null);

	/** Offered here (the web server's admin can turn it off). */
	get available(): boolean {
		return this.view?.available ?? false;
	}

	/** Turned on by the user: the AI actions show. */
	get enabled(): boolean {
		return !!this.view?.available && this.view.enabled;
	}

	async load() {
		try {
			this.view = await call<AiView>("ai.get");
		} catch {
			this.view = null;
		}
	}

	/** Saves the settings; `apiKey` replaces the saved key, `removeKey` drops it. */
	async save(settings: AiSettingsInput, apiKey: string | null, removeKey = false) {
		this.view = await call<AiView>("ai.save", { settings, apiKey, removeKey });
	}

	/** Starts a request; the caller keeps it and cancels it when it goes away. */
	run(task: AiTask): AiRun {
		const r = new AiRun(task);
		r.finished = r.start();
		return r;
	}
}

export const ai = new AiState();

app.onAccountOpen(() => {
	ai.view = null;
	return ai.load();
});
