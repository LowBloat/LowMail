<script lang="ts">
	/**
	 * OpenPGP for the message being written: Sign and Encrypt, the
	 * recipients without a public key (encrypting needs one for each), and
	 * the sender's public key as an attachment. Shown once the sender has a
	 * key (or the message was opened signed or encrypted).
	 */
	import { Button, Switch, toast } from "@codeatlasdev/ui";
	import { KeyRound } from "@lucide/svelte";
	import { compose } from "../../state/compose.svelte";
	import { pgp } from "../../state/pgp.svelte";
	import { errorText, t } from "../../i18n/index.svelte";
	import type { PgpReadiness } from "../../types";

	const d = $derived(compose.draft);
	let ready = $state<PgpReadiness | null>(null);
	/** The user chose Encrypt themselves: Autocrypt's advice no longer applies. */
	let touched = $state(false);
	let attaching = $state(false);

	const emails = $derived(d ? [...d.to, ...d.cc, ...d.bcc].map((a) => a.email.toLowerCase()) : []);
	const key = $derived(`${compose.account ?? ""}|${compose.fromEmail}|${emails.join(",")}`);

	$effect(() => {
		const k = key;
		const from = compose.fromEmail;
		const list = emails;
		const account = compose.account;
		const timer = setTimeout(() => {
			pgp.readiness(account, from, list).then(
				(r) => {
					if (k !== key) return;
					ready = r;
					if (r.recommend && !touched && d?.pgp && !d.pgp.encrypt) d.pgp.encrypt = true;
				},
				() => (ready = null),
			);
		}, 300);
		return () => clearTimeout(timer);
	});

	const shown = $derived(!!d && (!!ready?.ownKey || !!d.pgp?.sign || !!d.pgp?.encrypt));
	const missing = $derived(ready?.missing ?? []);

	function setSign(on: boolean) {
		if (d) d.pgp = { sign: on, encrypt: d.pgp?.encrypt ?? false };
	}

	function setEncrypt(on: boolean) {
		touched = true;
		if (d) d.pgp = { sign: d.pgp?.sign ?? false, encrypt: on };
	}

	async function attachKey() {
		attaching = true;
		try {
			compose.attach(await pgp.attachPublicKey(compose.account, compose.fromEmail));
		} catch (e) {
			toast.error(errorText(e));
		} finally {
			attaching = false;
		}
	}
</script>

{#if d && shown}
	<div class="lm-compose-pgp" data-testid="compose-pgp">
		<span class="lm-compose-pgp__label">{t("pgp.title")}</span>
		<Switch label={t("pgp.compose.sign")} checked={!!d.pgp?.sign} onchange={setSign} />
		<Switch label={t("pgp.compose.encrypt")} checked={!!d.pgp?.encrypt} disabled={!d.pgp?.encrypt && (missing.length > 0 || !ready?.ownKey)} onchange={setEncrypt} />
		<span class="lm-spacer"></span>
		{#if ready?.ownKey}
			<Button variant="ghost" size="sm" loading={attaching} onclick={attachKey}>
				{#snippet leading()}<KeyRound size={14} />{/snippet}
				{t("pgp.compose.attachKey")}
			</Button>
		{/if}
		{#if missing.length && emails.length}
			<p class="lm-compose-pgp__missing" class:lm-compose-pgp__missing--block={d.pgp?.encrypt} role={d.pgp?.encrypt ? "alert" : undefined}>
				{t("pgp.compose.missing", { list: missing.join(", ") })}
			</p>
		{:else if ready && !ready.ownKey}
			<p class="lm-compose-pgp__missing lm-compose-pgp__missing--block">{t("pgp.compose.noOwnKey", { email: compose.fromEmail })}</p>
		{/if}
	</div>
{/if}

<style>
	.lm-compose-pgp {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--ca-space-2) var(--ca-space-4);
		padding: var(--ca-space-2) var(--ca-space-4-5);
		border-bottom: 1px solid var(--ca-outline-subtle);
		font-size: var(--ca-font-size-button);
	}
	.lm-compose-pgp__label {
		color: var(--ca-text-secondary);
		font-weight: 600;
	}
	.lm-compose-pgp__missing {
		flex-basis: 100%;
		margin: 0;
		color: var(--ca-text-secondary);
	}
	.lm-compose-pgp__missing--block {
		color: var(--lm-danger);
	}
</style>
