<script lang="ts">
	import { AlertDialog, toast } from "@codeatlasdev/ui";
	import { callAs, currentAccountId } from "../../api";
	import { openLink } from "../../open-link";
	import { app } from "../../state/app.svelte";
	import { errorDetail, errorText, t } from "../../i18n/index.svelte";
	import type { Message, UnsubscribeInfo, UnsubscribeMethod, UnsubscribeOption, UnsubscribeResult } from "../../types";

	/**
	 * Confirms and runs `messages.unsubscribe`. The engine picks the method;
	 * the dialog says which one before anything is sent, and stays open with
	 * a spinner while the engine works. When that way fails (a refused or
	 * failed one-click, an e-mail that did not go out), the next way the
	 * message offers is offered instead.
	 */
	let { message, open = $bindable(false) }: { message: Message; open?: boolean } = $props();

	const info = $derived(message.unsubscribeInfo);

	/** Every way the message offers, the engine's choice first. */
	function options(i: UnsubscribeInfo): UnsubscribeOption[] {
		const { method, target, url, subject, body } = i;
		return [{ method, target, url, subject, body }, ...(i.alternatives ?? [])];
	}
	/** The way after `method`, to fall back on when it failed. */
	function after(i: UnsubscribeInfo | null, method: UnsubscribeMethod): UnsubscribeOption | null {
		if (!i) return null;
		const all = options(i);
		const at = all.findIndex((o) => o.method === method);
		return at >= 0 ? (all[at + 1] ?? null) : null;
	}

	/** Set after a failure: the way the dialog offers next, for this message. */
	let fallback = $state<UnsubscribeMethod | null>(null);
	const messageKey = $derived(`${message.folder}\u0000${message.uid}`);
	$effect(() => {
		void messageKey;
		fallback = null;
	});
	const option = $derived.by(() => {
		if (!info) return null;
		const all = options(info);
		return (fallback && all.find((o) => o.method === fallback)) || all[0];
	});

	/** The sender's domain, as people know it; the request may go elsewhere. */
	function senderDomain(m: Message) {
		return m.from[0]?.email.split("@").pop()?.toLowerCase() || m.unsubscribeInfo?.target || "";
	}
	const domain = $derived(senderDomain(message));

	const description = $derived.by(() => {
		if (!option) return "";
		if (option.method === "oneClick") return t("unsubscribe.oneClick", { target: option.target });
		if (option.method === "mail") return t(app.settings.saveSent ? "unsubscribe.mailCopy" : "unsubscribe.mail", { target: option.target });
		return t("unsubscribe.browser", { target: option.target });
	});
	const confirmLabel = $derived.by(() => {
		if (option?.method === "oneClick") return t("unsubscribe.confirmOneClick");
		if (option?.method === "mail") return t("unsubscribe.confirmMail");
		return t("unsubscribe.confirmBrowser");
	});

	function sameMessage(a: Message, b: Message) {
		return a.folder === b.folder && a.uid === b.uid;
	}

	async function run() {
		// The message, and the domain named in the toast, as they were when
		// the user confirmed: the reader may move on before the answer.
		const m = message;
		const sender = senderDomain(m);
		const chosen = option;
		if (!chosen) return;
		// A page: open it while the click still counts as a user gesture, so
		// the browser does not block the window.
		if (chosen.method === "browser" && chosen.url) {
			await openLink(chosen.url);
			return;
		}
		try {
			// The way the user confirmed, and nothing else.
			// The message's own account (the lists of every account).
			const result = await callAs<UnsubscribeResult>(message.account ?? currentAccountId(), "messages.unsubscribe", {
				folder: m.folder,
				uid: m.uid,
				method: chosen.method,
				saveCopy: app.settings.saveSent,
			});
			if (result.method === "browser") {
				if (result.url) await openLink(result.url);
				return;
			}
			if (m.unsubscribeInfo) m.unsubscribeInfo.unsubscribedAt = result.unsubscribedAt;
			if (sameMessage(m, message)) fallback = null;
			toast.success(result.method === "oneClick" ? t("unsubscribe.doneOneClick", { domain: sender }) : t("unsubscribe.doneMail", { target: result.target }));
		} catch (e) {
			const detail = errorDetail(e);
			const next = after(m.unsubscribeInfo, chosen.method);
			// The next time the dialog opens for this message, it offers the
			// next way; the toast's button gets there in one click.
			if (next && sameMessage(m, message)) fallback = next.method;
			const action = next ? { label: t(next.method === "mail" ? "unsubscribe.tryMail" : "unsubscribe.tryBrowser"), onClick: () => tryNext(m, next) } : undefined;
			toast.error(t("unsubscribe.failed"), { description: detail ? `${errorText(e)} (${detail})` : errorText(e), duration: 10000, action });
		}
	}

	/** The toast's button: a page opens at once (the click is the gesture); an e-mail is confirmed in the dialog first. */
	function tryNext(m: Message, next: UnsubscribeOption) {
		if (next.method === "browser" && next.url) {
			void openLink(next.url);
		} else if (sameMessage(m, message)) {
			fallback = next.method;
			open = true;
		}
	}
</script>

{#if info && option}
	<AlertDialog bind:open title={t("unsubscribe.title", { domain })} {description} {confirmLabel} cancelLabel={t("action.cancel")} onconfirm={run}>
		{#if fallback && option.method !== info.method}
			<p class="lm-unsub__note">{t("unsubscribe.fallbackNote")}</p>
		{/if}
		{#if option.method === "mail"}
			<!-- The e-mail's subject and body come from the message: show all
			     of what will go out from the user's account (the engine caps
			     the body) before they confirm. -->
			<dl class="lm-unsub__mail" aria-label={t("unsubscribe.preview")}>
				<dt class="lm-unsub__label">{t("unsubscribe.to")}</dt>
				<dd class="lm-unsub__value">{option.target}</dd>
				<dt class="lm-unsub__label">{t("unsubscribe.subject")}</dt>
				<dd class="lm-unsub__value">{option.subject}</dd>
				<dt class="lm-unsub__label">{t("unsubscribe.body")}</dt>
				{#if option.body?.trim()}
					<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
					<dd class="lm-unsub__value lm-unsub__body" tabindex="0">{option.body}</dd>
				{:else}
					<dd class="lm-unsub__value lm-unsub__empty">{t("unsubscribe.emptyBody")}</dd>
				{/if}
			</dl>
		{/if}
	</AlertDialog>
{/if}

<style>
	.lm-unsub__note {
		margin: 0 0 var(--ca-space-2);
		color: var(--ca-text-secondary);
		font-size: var(--ca-font-size-body2);
	}
	.lm-unsub__mail {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		gap: var(--ca-space-1) var(--ca-space-3);
		margin: 0;
		padding: var(--ca-space-2) var(--ca-space-3);
		border: 1px solid var(--ca-edge-surface);
		font-size: var(--ca-font-size-body2);
	}
	.lm-unsub__label {
		color: var(--ca-text-secondary);
	}
	.lm-unsub__value {
		margin: 0;
		color: var(--ca-text-primary);
		overflow-wrap: anywhere;
	}
	.lm-unsub__body {
		/* The whole body, scrolled when long: what is shown is what is sent. */
		max-height: var(--lm-preview-max-h);
		overflow-y: auto;
		white-space: pre-wrap;
	}
	.lm-unsub__empty {
		color: var(--ca-text-secondary);
		font-style: italic;
	}
</style>
