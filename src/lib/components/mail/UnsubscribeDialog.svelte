<script lang="ts">
	import { AlertDialog, toast } from "@codeatlasdev/ui";
	import { call, openExternal } from "../../api";
	import { errorDetail, errorText, t } from "../../i18n/index.svelte";
	import type { Message, UnsubscribeResult } from "../../types";

	/**
	 * Confirms and runs `messages.unsubscribe`. The engine picks the method;
	 * the dialog says which one before anything is sent, and stays open with
	 * a spinner while the engine works.
	 */
	let { message, open = $bindable(false) }: { message: Message; open?: boolean } = $props();

	const info = $derived(message.unsubscribeInfo);
	/** The sender's domain, as people know it; the request may go elsewhere. */
	function senderDomain(m: Message) {
		return m.from[0]?.email.split("@").pop()?.toLowerCase() || m.unsubscribeInfo?.target || "";
	}
	const domain = $derived(senderDomain(message));

	const description = $derived.by(() => {
		if (!info) return "";
		if (info.method === "oneClick") return t("unsubscribe.oneClick", { target: info.target });
		if (info.method === "mail") return t("unsubscribe.mail", { target: info.target });
		return t("unsubscribe.browser", { target: info.target });
	});
	/** The e-mail's body, shortened for the preview (the engine sends it whole). */
	const BODY_CHARS = 400;
	const BODY_LINES = 8;
	const body = $derived.by(() => {
		const full = info?.body?.trim() ?? "";
		let text = full.split(/\r?\n/).slice(0, BODY_LINES).join("\n");
		if (text.length > BODY_CHARS) text = text.slice(0, BODY_CHARS);
		return text.length < full.length ? `${text.trimEnd()}…` : text;
	});
	const confirmLabel = $derived.by(() => {
		if (info?.method === "oneClick") return t("unsubscribe.confirmOneClick");
		if (info?.method === "mail") return t("unsubscribe.confirmMail");
		return t("unsubscribe.confirmBrowser");
	});

	async function run() {
		// The message, and the domain named in the toast, as they were when
		// the user confirmed: the reader may move on before the answer.
		const m = message;
		const sender = senderDomain(m);
		const plan = m.unsubscribeInfo;
		// The engine already chose the page: open it while the click still
		// counts as a user gesture, so the browser does not block the window.
		if (plan?.method === "browser" && plan.url) {
			await openExternal(plan.url);
			return;
		}
		try {
			const result = await call<UnsubscribeResult>("messages.unsubscribe", { folder: m.folder, uid: m.uid });
			if (result.method === "browser") {
				if (result.url) await openExternal(result.url);
				return;
			}
			if (m.unsubscribeInfo) m.unsubscribeInfo.unsubscribedAt = result.unsubscribedAt;
			toast.success(result.method === "oneClick" ? t("unsubscribe.doneOneClick", { domain: sender }) : t("unsubscribe.doneMail", { target: result.target }));
		} catch (e) {
			const detail = errorDetail(e);
			toast.error(t("unsubscribe.failed"), { description: detail ? `${errorText(e)} (${detail})` : errorText(e), duration: 8000 });
		}
	}
</script>

{#if info}
	<AlertDialog bind:open title={t("unsubscribe.title", { domain })} {description} {confirmLabel} cancelLabel={t("action.cancel")} onconfirm={run}>
		{#if info.method === "mail"}
			<!-- The e-mail's subject and body come from the message: show what
			     will go out from the user's account before they confirm. -->
			<dl class="lm-unsub__mail" aria-label={t("unsubscribe.preview")}>
				<dt class="lm-unsub__label">{t("unsubscribe.to")}</dt>
				<dd class="lm-unsub__value">{info.target}</dd>
				<dt class="lm-unsub__label">{t("unsubscribe.subject")}</dt>
				<dd class="lm-unsub__value">{info.subject}</dd>
				<dt class="lm-unsub__label">{t("unsubscribe.body")}</dt>
				{#if body}
					<dd class="lm-unsub__value lm-unsub__body">{body}</dd>
				{:else}
					<dd class="lm-unsub__value lm-unsub__empty">{t("unsubscribe.emptyBody")}</dd>
				{/if}
			</dl>
		{/if}
	</AlertDialog>
{/if}

<style>
	.lm-unsub__mail {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		gap: var(--ca-space-1) var(--ca-space-3);
		margin: 0;
		padding: var(--ca-space-2) var(--ca-space-3);
		border: 1px solid var(--ca-outline-subtle);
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
		white-space: pre-wrap;
	}
	.lm-unsub__empty {
		color: var(--ca-text-secondary);
		font-style: italic;
	}
</style>
