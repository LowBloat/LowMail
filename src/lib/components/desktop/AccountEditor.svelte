<script lang="ts">
	/**
	 * Adds or edits a desktop account. A new account needs only the address
	 * and password: the servers are guessed and checked, and can be adjusted
	 * under "Server settings". Or it signs in with Google, Microsoft or an
	 * OpenID provider in the browser instead of a password (oauth).
	 */
	import { Alert, Button, Checkbox, Dialog, Divider, FormSection, NumberField, Flex, Select, Stack, Switch, TextField, toast } from "@codeatlasdev/ui";
	import { LogIn } from "@lucide/svelte";
	import { desktop, isMobile, type AccountOAuth, type OAuthKind, type OAuthProvider, type OAuthSignIn } from "../../api";
	import { app } from "../../state/app.svelte";
	import { errorDetail, errorText, t } from "../../i18n/index.svelte";
	import { isEmail } from "../../format";
	import type { AccountConfig, Endpoint, Security } from "../../types";

	let { account, first = false, dialog = false }: { account: AccountConfig | null; first?: boolean; dialog?: boolean } = $props();

	function blank(): AccountConfig {
		const ep = (port: number, security: Security): Endpoint => ({ host: "", port, security, acceptInvalidCerts: false });
		return { id: "", label: "", name: "", email: "", username: "", imap: ep(993, "tls"), smtp: ep(587, "startTls"), sieve: ep(4190, "startTls"), smtpAuth: true };
	}

	// The form edits a copy taken when the editor opens.
	const initial = (() => account)();
	let form = $state<AccountConfig>(initial ? structuredClone($state.snapshot(initial)) : blank());
	let password = $state("");
	let advanced = $state(!!initial);
	let sieveOn = $state(initial ? initial.sieve !== null : true);
	let busy = $state(false);
	let error = $state("");
	let detail = $state("");
	/** The address the servers were last discovered for. */
	let discoveredFor = $state("");
	const editing = !!initial;

	// oauth
	/** Providers this build can sign in with, and the one for the address. */
	let providers = $state<OAuthProvider[]>([]);
	let suggested = $state<OAuthKind | null>(null);
	/** A finished sign-in in the browser, saved with the account. */
	let signedIn = $state<OAuthSignIn | null>(null);
	/** How the account being edited signs in now. */
	let current = $state<AccountOAuth | null>(null);
	let generic = $state({ issuer: "", clientId: "", scopes: "" });
	let showGeneric = $state(false);
	let waiting = $state(false);

	$effect(() => {
		desktop
			.oauthProviders(null)
			.then((p) => (providers = p.available))
			.catch(() => {});
		if (initial)
			desktop
				.accountOAuth(initial.id)
				.then((o) => (current = o))
				.catch(() => {});
	});

	/** Suggests the provider of the address typed (domain or MX). */
	async function suggest() {
		const email = form.email.trim();
		if (!isEmail(email) || signedIn) return;
		suggested = (await desktop.oauthProviders(email).catch(() => null))?.suggested ?? null;
	}

	async function signInWith(provider: string) {
		error = "";
		detail = "";
		if (provider === "generic" && !showGeneric) {
			showGeneric = true;
			return;
		}
		waiting = true;
		try {
			const res = await desktop.oauthSignIn({
				provider,
				email: form.email.trim() || undefined,
				issuer: provider === "generic" ? generic.issuer.trim() : undefined,
				clientId: provider === "generic" ? generic.clientId.trim() : undefined,
				scopes: provider === "generic" ? generic.scopes.trim() : undefined,
				doneText: t("oauth.browserDone"),
				failedText: t("oauth.browserFailed"),
			});
			signedIn = res;
			form.email = res.email;
			form.username = res.email;
			if (!form.name.trim() && res.name) form.name = res.name;
			if (res.account) {
				form.imap = res.account.imap;
				form.smtp = res.account.smtp;
				sieveOn = res.account.sieve !== null;
				if (res.account.sieve) form.sieve = res.account.sieve;
				discoveredFor = res.email;
			}
			password = "";
		} catch (err) {
			if (!(err instanceof Error && err.message === "cancelled")) {
				error = errorText(err);
				detail = errorDetail(err) ?? "";
			}
		} finally {
			waiting = false;
		}
	}

	const securityOptions = $derived([
		{ value: "tls", label: t("account.security.tls") },
		{ value: "startTls", label: t("account.security.starttls") },
		{ value: "none", label: t("account.security.none") },
	]);

	function defaultPort(kind: "imap" | "smtp" | "sieve", security: Security) {
		if (kind === "imap") return security === "tls" ? 993 : 143;
		if (kind === "smtp") return security === "tls" ? 465 : security === "startTls" ? 587 : 25;
		return 4190;
	}

	function setSecurity(kind: "imap" | "smtp" | "sieve", value: string) {
		const ep = kind === "sieve" ? form.sieve : form[kind];
		if (!ep) return;
		const before = defaultPort(kind, ep.security);
		ep.security = value as Security;
		if (ep.port === before) ep.port = defaultPort(kind, ep.security);
	}

	async function discover() {
		const res = await desktop.discover(form.email.trim());
		form.imap = res.imap;
		form.smtp = res.smtp;
		form.sieve = res.sieve ?? form.sieve;
		sieveOn = res.sieve !== null;
		discoveredFor = form.email.trim();
	}

	function close() {
		app.editingAccount = undefined;
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		error = "";
		detail = "";
		const email = form.email.trim();
		if (!isEmail(email)) {
			error = t("account.invalidEmail");
			return;
		}
		if (!editing && !password && !signedIn) {
			error = t("account.passwordRequired");
			return;
		}
		busy = true;
		try {
			form.email = email;
			if (!form.username.trim() || signedIn) form.username = email;
			if (!form.imap.host || (!advanced && discoveredFor !== email)) await discover();
			const toSave: AccountConfig = { ...$state.snapshot(form), sieve: sieveOn ? $state.snapshot(form.sieve) : null };
			if (toSave.sieve && !toSave.sieve.host) toSave.sieve.host = toSave.imap.host;
			// A cleared port means the usual one.
			for (const kind of ["imap", "smtp", "sieve"] as const) {
				const endpoint = toSave[kind];
				if (endpoint) endpoint.port ||= defaultPort(kind, endpoint.security);
			}
			const grant = signedIn?.grant ?? null;
			await desktop.testAccount(toSave, grant ? null : password || null, grant);
			const saved = await desktop.saveAccount(toSave, grant ? null : password || null, grant);
			await app.reloadAccounts();
			toast.success(editing ? t("account.saved") : t("account.added", { email: saved.email }));
			close();
			if (!editing || app.account?.id === saved.id) await app.openAccount(saved.id);
		} catch (err) {
			error = errorText(err);
			detail = errorDetail(err) ?? "";
			advanced = true;
		} finally {
			busy = false;
		}
	}
</script>

{#snippet fields()}
	<form id="lm-account-form" onsubmit={submit}>
		<Stack gap="5">
			<TextField label={t("account.name")} description={t("account.nameHint")} bind:value={form.name} autocomplete="name" />
			<TextField label={t("account.email")} type="email" bind:value={form.email} autocomplete="email" required onblur={() => void suggest()} />
			{#if signedIn}
				<Alert severity="success" title={t("oauth.signedInAs", { name: signedIn.providerName, email: signedIn.email })}>
					{t(isMobile ? "oauth.storedApp" : "oauth.stored")}
				</Alert>
				<Button variant="ghost" size="sm" onclick={() => (signedIn = null)}>{t("oauth.usePassword")}</Button>
			{:else}
				<TextField
					label={t("account.password")}
					type="password"
					revealable
					bind:value={password}
					autocomplete="current-password"
					description={current
						? t("oauth.passwordReplaces", { name: current.name })
						: editing
							? t("account.passwordKeep")
							: t(isMobile ? "account.passwordStoredApp" : "account.passwordStored")}
				/>
				{#if providers.length}
					<Divider />
					{#if current}<p class="lm-muted lm-oauth-note">{t("oauth.current", { name: current.name })}</p>{/if}
					<Flex gap="2" wrap>
						{#each providers as p (p.id)}
							<Button
								variant={suggested === p.id ? "filled" : "outlined"}
								size="sm"
								loading={waiting}
								data-provider={p.id}
								onclick={() => void signInWith(p.id)}
							>
								{#snippet leading()}<LogIn size={15} />{/snippet}
								{p.id === "generic" ? t("oauth.otherProvider") : t("oauth.signInWith", { name: p.name })}
							</Button>
						{/each}
					</Flex>
					{#if showGeneric}
						<FormSection title={t("oauth.genericTitle")} description={t("oauth.genericHint")} layout="stack">
							<TextField label={t("oauth.issuer")} bind:value={generic.issuer} placeholder={t("oauth.issuerExample")} />
							<TextField label={t("oauth.clientId")} bind:value={generic.clientId} />
							<TextField label={t("oauth.scopes")} description={t("oauth.scopesHint")} bind:value={generic.scopes} />
							<Button variant="outlined" size="sm" loading={waiting} onclick={() => void signInWith("generic")}>{t("oauth.signIn")}</Button>
						</FormSection>
					{/if}
					{#if waiting}
						<Alert severity="info">{t("oauth.waiting")}</Alert>
						<Button variant="ghost" size="sm" onclick={() => void desktop.oauthCancel()}>{t("action.cancel")}</Button>
					{/if}
				{/if}
			{/if}
			<Checkbox label={t("account.serverSettings")} bind:checked={advanced} />
			{#if advanced}
				<FormSection title={t("account.incoming")} layout="stack">
					<Flex gap="2.5" wrap>
						<div class="lm-grow"><TextField label={t("account.host")} bind:value={form.imap.host} placeholder={t("account.imapHostExample")} /></div>
						<div class="lm-port"><NumberField label={t("account.port")} min={1} max={65535} bind:value={form.imap.port} /></div>
						<Select label={t("account.security")} value={form.imap.security} options={securityOptions} onchange={(v) => setSecurity("imap", v)} />
					</Flex>
					<TextField label={t("account.username")} description={t("account.usernameHint")} bind:value={form.username} />
				</FormSection>
				<FormSection title={t("account.outgoing")} layout="stack">
					<Flex gap="2.5" wrap>
						<div class="lm-grow"><TextField label={t("account.host")} bind:value={form.smtp.host} placeholder={t("account.smtpHostExample")} /></div>
						<div class="lm-port"><NumberField label={t("account.port")} min={1} max={65535} bind:value={form.smtp.port} /></div>
						<Select label={t("account.security")} value={form.smtp.security} options={securityOptions} onchange={(v) => setSecurity("smtp", v)} />
					</Flex>
					<Switch label={t("account.smtpAuth")} bind:checked={form.smtpAuth} />
				</FormSection>
				<FormSection title={t("account.sieve")} description={t("account.sieveHint")} layout="stack">
					<Switch label={t("account.sieveOn")} bind:checked={sieveOn} />
					{#if sieveOn && form.sieve}
						<Flex gap="2.5" wrap>
							<div class="lm-grow"><TextField label={t("account.host")} bind:value={form.sieve.host} placeholder={form.imap.host} /></div>
							<div class="lm-port"><NumberField label={t("account.port")} min={1} max={65535} bind:value={form.sieve.port} /></div>
							<Select label={t("account.security")} value={form.sieve.security} options={securityOptions} onchange={(v) => setSecurity("sieve", v)} />
						</Flex>
					{/if}
				</FormSection>
				<Checkbox
					label={t("account.invalidCerts")}
					checked={form.imap.acceptInvalidCerts}
					onchange={(c) => {
						form.imap.acceptInvalidCerts = c;
						form.smtp.acceptInvalidCerts = c;
						if (form.sieve) form.sieve.acceptInvalidCerts = c;
					}}
				/>
				<TextField label={t("account.label")} description={t("account.labelHint")} bind:value={form.label} />
			{/if}
			{#if error}
				<!-- Under the server settings, which a refused sign-in opens: out of sight without this. -->
				<div {@attach (el) => el.scrollIntoView({ block: "nearest" })}><Alert severity="error" title={error}>{detail}</Alert></div>
			{/if}
		</Stack>
	</form>
{/snippet}

{#if dialog}
	<Dialog open title={editing ? t("account.edit") : t("account.add")} size="lg" onOpenChange={(o) => !o && close()}>
		{@render fields()}
		{#snippet actions()}
			<Flex gap="2" justify="end">
				<Button variant="ghost" onclick={close}>{t("action.cancel")}</Button>
				<Button variant="filled" loading={busy} onclick={() => (document.getElementById("lm-account-form") as HTMLFormElement | null)?.requestSubmit()}>{editing ? t("action.save") : t("account.connect")}</Button>
			</Flex>
		{/snippet}
	</Dialog>
{:else}
	<div class="lm-welcome">
		<div class="lm-welcome__card">
			<img src="./favicon.svg" width="44" height="44" alt="" />
			<h1>{first ? t("account.welcome") : t("account.add")}</h1>
			<p class="lm-muted">{t("account.welcomeHint")}</p>
			{@render fields()}
			<Flex gap="2" justify="end">
				{#if !first}<Button variant="ghost" onclick={close}>{t("action.cancel")}</Button>{/if}
				<Button variant="filled" loading={busy} onclick={() => (document.getElementById("lm-account-form") as HTMLFormElement | null)?.requestSubmit()}>{t("account.connect")}</Button>
			</Flex>
		</div>
	</div>
{/if}

<style>
	.lm-welcome {
		flex: 1;
		overflow: auto;
		display: flex;
		justify-content: center;
		padding: var(--ca-space-12) var(--ca-space-5);
	}
	.lm-welcome__card {
		width: 100%;
		max-width: var(--lm-form-w);
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-4-5);
	}
	.lm-welcome__card h1 {
		margin: var(--ca-space-2) 0 0;
		font-size: var(--ca-font-size-h3);
	}
	.lm-welcome__card p {
		margin: 0 0 var(--ca-space-2);
	}
	.lm-grow {
		flex: 1;
		min-width: var(--lm-host-min-w);
	}
	.lm-port {
		width: var(--lm-port-w);
	}
	.lm-oauth-note {
		margin: 0;
	}
</style>
