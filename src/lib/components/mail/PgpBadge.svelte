<script lang="ts">
	/**
	 * OpenPGP next to the sender, beside the SPF/DKIM/DMARC pills: whether
	 * the message was encrypted and who signed it, with the key's details in
	 * a popover.
	 */
	import { Badge, Popover } from "@codeatlasdev/ui";
	import { Lock, PenLine } from "@lucide/svelte";
	import { t } from "../../i18n/index.svelte";
	import { fullDate } from "../../format";
	import { groupFingerprint } from "../../state/pgp.svelte";
	import type { PgpInfo } from "../../types";

	let { info }: { info: PgpInfo } = $props();

	const sig = $derived(info.signature);
	const signer = $derived(sig?.signer?.replace(/\s*<[^>]*>\s*$/, "") || sig?.signer || "");
	const sigTone = $derived(sig?.state === "verified" ? "success" : sig?.state === "bad" ? "danger" : sig?.state === "mismatch" ? "warning" : "neutral");
	const sigLabel = $derived.by(() => {
		switch (sig?.state) {
			case "verified":
				return t("pgp.sig.verified", { who: signer });
			case "mismatch":
				return t("pgp.sig.mismatch", { who: signer });
			case "unknownKey":
				return t("pgp.sig.unknownKey");
			case "bad":
				return t("pgp.sig.bad");
			default:
				return "";
		}
	});
	const encLabel = $derived(info.decryption === "decrypted" ? t("pgp.enc.decrypted") : t("pgp.enc.encrypted"));
	const summary = $derived([info.encrypted ? encLabel : "", sigLabel].filter(Boolean).join(" · "));
</script>

<Popover align="start">
	{#snippet triggerChild(props)}
		<button
			{...props}
			type="button"
			class="lm-pgp-badge"
			class:lm-pgp-badge--ok={sig?.state === "verified" || (info.encrypted && info.decryption === "decrypted" && !sig)}
			class:lm-pgp-badge--bad={sig?.state === "bad" || info.decryption === "failed"}
			aria-label={summary}
			title={summary}
			data-testid="pgp-badge"
		>
			{#if info.encrypted}
				<Lock size={13} aria-hidden="true" />
				<Badge tone={info.decryption === "decrypted" ? "success" : info.decryption === "failed" ? "danger" : "neutral"} subtle size="sm">{encLabel}</Badge>
			{/if}
			{#if sig}
				<PenLine size={13} aria-hidden="true" />
				<Badge tone={sigTone} subtle size="sm">{sigLabel}</Badge>
			{/if}
		</button>
	{/snippet}
	<div class="lm-pgp-badge__details">
		<p class="lm-pgp-badge__title">{t("pgp.title")}</p>
		<dl>
			{#if info.encrypted}
				<dt>{t("pgp.details.encryption")}</dt>
				<dd>{encLabel}{#if info.inline} · {t("pgp.details.inline")}{/if}</dd>
			{/if}
			{#if sig}
				<dt>{t("pgp.details.signature")}</dt>
				<dd>{sigLabel}</dd>
				{#if sig.signer}<dt>{t("pgp.details.signer")}</dt><dd>{sig.signer}</dd>{/if}
				{#if sig.fingerprint}<dt>{t("pgp.fingerprint")}</dt><dd class="lm-pgp-badge__fp">{groupFingerprint(sig.fingerprint)}</dd>{:else if sig.keyId}<dt>{t("pgp.details.keyId")}</dt><dd class="lm-pgp-badge__fp">{sig.keyId}</dd>{/if}
				{#if sig.source}<dt>{t("pgp.details.source")}</dt><dd>{t(`pgp.source.${sig.source}`)}</dd>{/if}
				{#if sig.created}<dt>{t("pgp.details.signed")}</dt><dd>{fullDate(sig.created)}</dd>{/if}
			{/if}
		</dl>
		{#if sig?.source === "autocrypt" && sig.state === "verified"}
			<p class="lm-hint">{t("pgp.details.autocryptHint")}</p>
		{/if}
	</div>
</Popover>

<style>
	.lm-pgp-badge {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--ca-space-1);
		padding: var(--ca-space-0-5) var(--ca-space-1-5);
		border: 1px solid var(--ca-edge-surface);
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		cursor: pointer;
		/* A narrow reader: the label shortens (the title has it all) instead
		   of running over the date. */
		max-width: 100%;
		min-width: 0;
		overflow: hidden;
	}
	.lm-pgp-badge:hover {
		background: var(--lm-row-hover);
	}
	.lm-pgp-badge--ok {
		color: var(--ca-semantic-success, var(--ca-text-secondary));
	}
	.lm-pgp-badge--bad {
		color: var(--lm-danger);
		border-color: var(--lm-danger);
	}
	.lm-pgp-badge__details {
		max-width: var(--lm-popover-w);
		font-size: var(--ca-font-size-button);
	}
	.lm-pgp-badge__details p {
		margin: 0;
	}
	.lm-pgp-badge__title {
		font-weight: 650;
	}
	.lm-pgp-badge__details dl {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: var(--ca-space-2) var(--ca-space-3-5);
		margin: var(--ca-space-3) 0;
	}
	.lm-pgp-badge__details dt {
		color: var(--ca-text-secondary);
		font-weight: 600;
	}
	.lm-pgp-badge__details dd {
		margin: 0;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.lm-pgp-badge__fp {
		font-family: var(--ca-font-mono);
		font-size: var(--ca-font-size-body2);
	}
</style>
