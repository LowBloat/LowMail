<script lang="ts">
	import { Alert, AuthCard, Button, Stack, TextField } from "@codeatlasdev/ui";
	import { LogIn } from "@lucide/svelte";
	import { desktop, type AccountOAuth } from "../../api";
	import { app } from "../../state/app.svelte";
	import { errorText, t } from "../../i18n/index.svelte";
	import type { AccountConfig } from "../../types";

	let { account }: { account: AccountConfig } = $props();

	let password = $state("");
	let busy = $state(false);
	let error = $state("");
	/** The account signs in with a provider: ask to sign in there again. */
	let oauth = $state<AccountOAuth | null>(null);

	$effect(() => {
		const id = account.id;
		oauth = null;
		desktop
			.accountOAuth(id)
			.then((o) => {
				if (account.id === id) oauth = o;
			})
			.catch(() => {});
	});

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (!password) return;
		busy = true;
		error = "";
		try {
			await app.openAccount(account.id, password);
			password = "";
		} catch (err) {
			error = errorText(err);
		} finally {
			busy = false;
		}
	}

	async function signInAgain() {
		if (!oauth) return;
		busy = true;
		error = "";
		try {
			const res = await desktop.oauthSignIn({
				provider: oauth.provider,
				account: account.id,
				email: account.email,
				doneText: t("oauth.browserDone"),
				failedText: t("oauth.browserFailed"),
			});
			await app.openAccount(account.id, null, res.grant);
		} catch (err) {
			if (!(err instanceof Error && err.message === "cancelled")) error = errorText(err);
		} finally {
			busy = false;
		}
	}
</script>

<div class="lm-password">
	{#if oauth}
		<AuthCard title={t("oauth.again", { email: account.email })} subtitle={t("oauth.againWhy", { name: oauth.name })}>
			<Stack gap={12}>
				{#if busy}<Alert severity="info">{t("oauth.waiting")}</Alert>{/if}
				{#if error}<Alert severity="error">{error}</Alert>{/if}
				<Button variant="filled" fullWidth loading={busy} onclick={signInAgain}>
					{#snippet leading()}<LogIn size={15} />{/snippet}
					{t("oauth.signInWith", { name: oauth.name })}
				</Button>
				{#if busy}<Button variant="ghost" fullWidth onclick={() => void desktop.oauthCancel()}>{t("action.cancel")}</Button>{/if}
				<Button variant="ghost" fullWidth onclick={() => ((app.passwordFor = null), (app.editingAccount = account))}>{t("account.edit")}</Button>
			</Stack>
		</AuthCard>
	{:else}
		<AuthCard title={t("account.passwordFor", { email: account.email })} subtitle={t("account.passwordWhy")}>
			<form onsubmit={submit}>
				<Stack gap={12}>
					<TextField label={t("login.password")} type="password" revealable bind:value={password} autocomplete="current-password" />
					{#if error}<Alert severity="error">{error}</Alert>{/if}
					<Button variant="filled" type="submit" fullWidth loading={busy}>{t("account.connect")}</Button>
					<Button variant="ghost" fullWidth onclick={() => ((app.passwordFor = null), (app.editingAccount = account))}>{t("account.edit")}</Button>
				</Stack>
			</form>
		</AuthCard>
	{/if}
</div>

<style>
	.lm-password {
		flex: 1;
		display: grid;
		place-items: center;
		padding: var(--ca-space-8);
	}
</style>
