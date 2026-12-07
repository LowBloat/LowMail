<script lang="ts">
	/**
	 * What OpenPGP means for the open message, above its body: unlock to
	 * read it, no key for it, a broken or forged signature, a signer whose
	 * key is unknown (with a WKD lookup).
	 */
	import { Button } from "@codeatlasdev/ui";
	import { KeyRound, Lock, ShieldAlert, ShieldQuestionMark } from "@lucide/svelte";
	import { t } from "../../i18n/index.svelte";
	import { keyOfMessage, mail } from "../../state/mail.svelte";
	import { pgp } from "../../state/pgp.svelte";
	import type { Message } from "../../types";

	let { message }: { message: Message } = $props();

	const info = $derived(message.pgp);
	const sig = $derived(info?.signature);
	const from = $derived(message.from[0]?.email ?? "");

	async function unlock() {
		if (await pgp.askUnlock(message.account ?? null, info?.keys[0] ?? null)) {
			if (!message.account) void pgp.load();
			void mail.openMessage(keyOfMessage(message));
		}
	}

	async function lookup() {
		if (from && (await pgp.lookup(from))) void mail.openMessage(keyOfMessage(message));
	}
</script>

{#if info?.decryption === "locked"}
	<div class="lm-pgp-notice" role="note" data-testid="pgp-locked">
		<Lock size={16} aria-hidden="true" />
		<span>{t("pgp.notice.locked")}</span>
		<span class="lm-spacer"></span>
		<Button variant="filled" size="sm" onclick={unlock}>{t("pgp.unlock.action")}</Button>
	</div>
{:else if info?.decryption === "noKey"}
	<div class="lm-pgp-notice lm-pgp-notice--quiet" role="note">
		<Lock size={16} aria-hidden="true" />
		<span>{t("pgp.notice.noKey")}</span>
	</div>
{:else if info?.decryption === "failed"}
	<div class="lm-pgp-notice lm-pgp-notice--danger" role="alert">
		<ShieldAlert size={16} aria-hidden="true" />
		<span>{t("pgp.notice.failed")}</span>
	</div>
{/if}
{#if sig?.state === "bad"}
	<div class="lm-pgp-notice lm-pgp-notice--danger" role="alert">
		<ShieldAlert size={16} aria-hidden="true" />
		<span>{t("pgp.notice.bad")}</span>
	</div>
{:else if sig?.state === "mismatch"}
	<div class="lm-pgp-notice lm-pgp-notice--warn" role="note">
		<ShieldQuestionMark size={16} aria-hidden="true" />
		<span>{t("pgp.notice.mismatch", { who: sig.signer ?? "", from })}</span>
	</div>
{:else if sig?.state === "unknownKey" && !message.account}
	<div class="lm-pgp-notice lm-pgp-notice--quiet" role="note">
		<KeyRound size={16} aria-hidden="true" />
		<span>{t("pgp.notice.unknownKey")}</span>
		<span class="lm-spacer"></span>
		{#if from}<Button variant="ghost" size="sm" loading={pgp.busy} onclick={lookup}>{t("pgp.notice.lookup")}</Button>{/if}
	</div>
{/if}

<style>
	.lm-pgp-notice {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--ca-space-2-5);
		margin: 0 var(--ca-space-7) var(--ca-space-3-5);
		padding: var(--ca-space-2-5) var(--ca-space-4);
		border: 1px solid var(--ca-outline-default);
		border-left: var(--lm-accent) solid var(--lm-signal);
		background: var(--ca-surface-sunken);
		font-size: var(--ca-font-size-button);
	}
	.lm-pgp-notice--quiet {
		border-left-color: var(--ca-outline-default);
	}
	.lm-pgp-notice--warn {
		border-left-color: var(--lm-flag);
	}
	.lm-pgp-notice--danger {
		border-color: var(--lm-danger);
		border-left-color: var(--lm-danger);
	}
	.lm-pgp-notice--danger :global(svg) {
		color: var(--lm-danger);
	}
	@media (max-width: 520px) {
		.lm-pgp-notice {
			margin-left: var(--ca-space-4-5);
			margin-right: var(--ca-space-4-5);
		}
	}
</style>
