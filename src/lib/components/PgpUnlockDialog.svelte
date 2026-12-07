<script lang="ts">
	/**
	 * Asks for the OpenPGP passphrase (`pgp.askUnlock`). The passphrase goes
	 * to the engine and is cleared from this field at once; on the web the
	 * unlocked key stays in the server's memory for the session.
	 */
	import { Button, Dialog, Row, TextField } from "@codeatlasdev/ui";
	import { focusTextField } from "@codeatlasdev/ui/actions";
	import { isDesktop } from "../api";
	import { pgp } from "../state/pgp.svelte";
	import { t } from "../i18n/index.svelte";

	const req = $derived(pgp.unlocking);
	let passphrase = $state("");
	let error = $state("");
	let busy = $state(false);
	let input = $state<HTMLInputElement | null>(null);

	$effect(() => {
		const el = input;
		if (el) requestAnimationFrame(() => focusTextField(el));
	});

	$effect(() => {
		if (!req) {
			passphrase = "";
			error = "";
		}
	});

	async function submit(e?: SubmitEvent) {
		e?.preventDefault();
		if (!req || !passphrase || busy) return;
		busy = true;
		const typed = passphrase;
		passphrase = "";
		const failure = await pgp.unlock(typed, req.fingerprint, req.account);
		busy = false;
		if (failure) {
			error = failure;
			input?.focus();
			return;
		}
		pgp.finishUnlock(true);
	}
</script>

{#if req}
	<Dialog open title={t("pgp.unlock.title")} description={isDesktop ? t("pgp.unlock.hintDesktop") : t("pgp.unlock.hintWeb")} size="sm" onOpenChange={(o) => !o && pgp.finishUnlock(false)}>
		<form id="lm-pgp-unlock" onsubmit={submit}>
			<TextField label={t("pgp.passphrase")} type="password" autocomplete="off" revealable bind:value={passphrase} bind:ref={input} error={error || undefined} />
		</form>
		{#snippet actions()}
			<Row gap={8} justify="flex-end">
				<Button variant="ghost" onclick={() => pgp.finishUnlock(false)}>{t("action.cancel")}</Button>
				<Button variant="filled" loading={busy} disabled={!passphrase} onclick={() => submit()}>{t("pgp.unlock.action")}</Button>
			</Row>
		{/snippet}
	</Dialog>
{/if}
