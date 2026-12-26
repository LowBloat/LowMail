<script lang="ts">
	/**
	 * OpenPGP: the account's keys (create, import, unlock, export, delete),
	 * signing and Autocrypt preferences, and the correspondents' public keys
	 * (import, WKD lookup). Passphrases are sent to the engine and cleared.
	 */
	import { Alert, Badge, Button, FormSection, Flex, Select, SettingItem, Stack, Switch, TextArea, TextField } from "@codeatlasdev/ui";
	import { Download, KeyRound, Lock, LockOpen, Plus, Search, Trash2, Upload } from "@lucide/svelte";
	import { isDesktop } from "../../api";
	import { app } from "../../state/app.svelte";
	import { confirm } from "../../state/dialogs.svelte";
	import { groupFingerprint, pgp } from "../../state/pgp.svelte";
	import { t } from "../../i18n/index.svelte";
	import { listDate } from "../../format";

	type Mode = "none" | "generate" | "import" | "importPublic";
	let mode = $state<Mode>("none");
	let email = $state("");
	let name = $state("");
	let passphrase = $state("");
	let repeat = $state("");
	let armored = $state("");
	let lookupEmail = $state("");
	let fileInput: HTMLInputElement | undefined = $state();

	$effect(() => {
		void app.account?.id;
		void pgp.load();
		void pgp.loadPublic();
	});

	const addresses = $derived([...new Set([app.account?.email ?? "", ...app.identities.map((i) => i.email)].filter(Boolean).map((e) => e.toLowerCase()))]);
	const passphraseError = $derived(passphrase && passphrase.length < 8 ? t("pgp.passphraseShort") : repeat && repeat !== passphrase ? t("pgp.passphraseMismatch") : "");
	const opts = (pairs: [string, string][]) => pairs.map(([value, label]) => ({ value, label }));

	function start(next: Mode) {
		mode = next;
		email = addresses[0] ?? "";
		name = app.defaultIdentity?.name ?? "";
		passphrase = "";
		repeat = "";
		armored = "";
	}

	function close() {
		start("none");
	}

	async function generate() {
		if (passphraseError || !passphrase || repeat !== passphrase) return;
		const secret = passphrase;
		passphrase = repeat = "";
		if (await pgp.generate(email, name, secret)) close();
	}

	async function importSecret() {
		if (!armored.trim() || !passphrase) return;
		const secret = passphrase;
		passphrase = "";
		if (await pgp.importSecret(armored, secret)) close();
	}

	async function importPublic() {
		if (armored.trim() && (await pgp.importPublic(armored))) close();
	}

	async function readFile(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		input.value = "";
		if (file && file.size < 1024 * 1024) armored = await file.text();
	}

	async function removeKey(fingerprint: string, userId: string) {
		if (!(await confirm({ title: t("pgp.delete.title", { who: userId }), description: t("pgp.delete.body"), confirmLabel: t("action.delete"), destructive: true }))) return;
		await pgp.deleteSecret(fingerprint);
	}

	async function lookup() {
		const e = lookupEmail.trim();
		if (e && (await pgp.lookup(e))) lookupEmail = "";
	}

	function sourceLabel(source: string): string {
		return t(`pgp.source.${source}`);
	}
</script>

<h2>{t("pgp.title")}</h2>
<p class="lm-muted lm-pgp__intro">{t("pgp.intro")}</p>
{#if !isDesktop}
	<Alert severity="warning" title={t("pgp.trust.title")}>{t("pgp.trust.web")}</Alert>
{/if}

<FormSection title={t("pgp.keys")} layout="stack">
	{#if pgp.keys.length}
		<ul class="lm-pgp__list" data-testid="pgp-keys">
			{#each pgp.keys as k (k.fingerprint)}
				<li class="lm-pgp__key">
					<KeyRound size={18} aria-hidden="true" />
					<div class="lm-pgp__info">
						<span class="lm-pgp__name">{k.userId}</span>
						<span class="lm-hint lm-pgp__fp" title={t("pgp.fingerprint")}>{groupFingerprint(k.fingerprint)}</span>
						<span class="lm-hint">{k.algorithm} · {t("pgp.created", { date: listDate(k.created) })}{#if k.expires} · {t("pgp.expires", { date: listDate(k.expires) })}{/if}</span>
					</div>
					{#if k.unlocked}
						<Badge tone="success" subtle size="sm">{t("pgp.unlocked")}</Badge>
						<Button variant="ghost" size="sm" onclick={() => pgp.lock()}>
							{#snippet leading()}<Lock size={14} />{/snippet}
							{t("pgp.lock")}
						</Button>
					{:else}
						<Badge tone="neutral" subtle size="sm">{t("pgp.locked")}</Badge>
						<Button variant="outlined" size="sm" onclick={() => pgp.askUnlock(null, k.fingerprint).then(() => pgp.load())}>
							{#snippet leading()}<LockOpen size={14} />{/snippet}
							{t("pgp.unlock.action")}
						</Button>
					{/if}
					<Button variant="ghost" size="sm" onclick={() => pgp.exportPublic(k.fingerprint)}>
						{#snippet leading()}<Download size={14} />{/snippet}
						{t("pgp.exportPublic")}
					</Button>
					<Button variant="ghost" tone="danger" size="sm" aria-label={t("action.delete")} onclick={() => removeKey(k.fingerprint, k.userId)}><Trash2 size={14} /></Button>
				</li>
			{/each}
		</ul>
	{:else}
		<p class="lm-hint">{t("pgp.noKeys")}</p>
	{/if}

	{#if mode === "generate"}
		<form class="lm-pgp__form" onsubmit={(e) => (e.preventDefault(), void generate())}>
			<Stack gap="5">
				<Select label={t("pgp.address")} value={email} options={addresses.map((a) => ({ value: a, label: a }))} onchange={(v) => (email = v)} />
				<TextField label={t("pgp.name")} bind:value={name} autocomplete="off" />
				<TextField label={t("pgp.passphrase")} description={t("pgp.passphraseHint")} type="password" autocomplete="new-password" revealable bind:value={passphrase} error={passphraseError || undefined} />
				<TextField label={t("pgp.passphraseRepeat")} type="password" autocomplete="new-password" bind:value={repeat} />
				<p class="lm-hint">{t("pgp.generateHint")}</p>
				<Flex gap="2" justify="end">
					<Button variant="ghost" onclick={close}>{t("action.cancel")}</Button>
					<Button variant="filled" type="submit" loading={pgp.busy} disabled={!email || !passphrase || !!passphraseError || repeat !== passphrase}>{t("pgp.generate")}</Button>
				</Flex>
			</Stack>
		</form>
	{:else if mode === "import"}
		<form class="lm-pgp__form" onsubmit={(e) => (e.preventDefault(), void importSecret())}>
			<Stack gap="5">
				<TextArea label={t("pgp.importSecret.label")} description={t("pgp.importSecret.hint")} rows={6} bind:value={armored} spellcheck={false} />
				<div><Button variant="ghost" size="sm" onclick={() => fileInput?.click()}>
					{#snippet leading()}<Upload size={14} />{/snippet}
					{t("pgp.fromFile")}
				</Button></div>
				<TextField label={t("pgp.passphrase")} type="password" autocomplete="off" revealable bind:value={passphrase} />
				<Flex gap="2" justify="end">
					<Button variant="ghost" onclick={close}>{t("action.cancel")}</Button>
					<Button variant="filled" type="submit" loading={pgp.busy} disabled={!armored.trim() || !passphrase}>{t("pgp.import")}</Button>
				</Flex>
			</Stack>
		</form>
	{:else}
		<Flex gap="2" wrap>
			<Button variant="outlined" onclick={() => start("generate")}>
				{#snippet leading()}<Plus size={15} />{/snippet}
				{t("pgp.generate")}
			</Button>
			<Button variant="ghost" onclick={() => start("import")}>
				{#snippet leading()}<Upload size={15} />{/snippet}
				{t("pgp.importSecret")}
			</Button>
		</Flex>
	{/if}
</FormSection>

<FormSection title={t("pgp.preferences")} layout="list">
	<SettingItem label={t("pgp.signAll")} description={t("pgp.signAll.hint")}>
		<Switch checked={pgp.settings.signAll} aria-label={t("pgp.signAll")} onchange={(v) => pgp.saveSettings({ signAll: v })} />
	</SettingItem>
	<SettingItem label={t("pgp.autocrypt")} description={t("pgp.autocrypt.hint")}>
		<Switch checked={pgp.settings.autocrypt} aria-label={t("pgp.autocrypt")} onchange={(v) => pgp.saveSettings({ autocrypt: v })} />
	</SettingItem>
	<SettingItem label={t("pgp.preferEncrypt")} description={t("pgp.preferEncrypt.hint")}>
		<Switch checked={pgp.settings.preferEncrypt} aria-label={t("pgp.preferEncrypt")} onchange={(v) => pgp.saveSettings({ preferEncrypt: v })} />
	</SettingItem>
	<SettingItem label={t("pgp.autoLock")} description={isDesktop ? t("pgp.autoLock.hintDesktop") : t("pgp.autoLock.hintWeb")}>
		<Select
			aria-label={t("pgp.autoLock")}
			size="sm"
			value={String(pgp.settings.autoLockMinutes)}
			options={opts([["5", t("pgp.autoLock.minutes", { n: 5 })], ["15", t("pgp.autoLock.minutes", { n: 15 })], ["60", t("pgp.autoLock.minutes", { n: 60 })], ["240", t("pgp.autoLock.minutes", { n: 240 })], ["0", t("pgp.autoLock.never")]])}
			onchange={(v) => pgp.saveSettings({ autoLockMinutes: Number(v) })}
		/>
	</SettingItem>
</FormSection>

<FormSection title={t("pgp.publicKeys")} description={t("pgp.publicKeys.hint")} layout="stack">
	{#if pgp.publicKeys.length}
		<ul class="lm-pgp__list" data-testid="pgp-public-keys">
			{#each pgp.publicKeys as k (k.email)}
				<li class="lm-pgp__key">
					<div class="lm-pgp__info">
						<span class="lm-pgp__name">{k.email}</span>
						<span class="lm-hint lm-pgp__fp">{groupFingerprint(k.fingerprint)}</span>
					</div>
					<Badge tone="neutral" subtle size="sm">{sourceLabel(k.source)}</Badge>
					{#if k.preferEncrypt}<Badge tone="brand" subtle size="sm">{t("pgp.mutual")}</Badge>{/if}
					{#if !k.canEncrypt}<Badge tone="warning" subtle size="sm">{t("pgp.cannotEncrypt")}</Badge>{/if}
					<Button variant="ghost" tone="danger" size="sm" aria-label={t("action.remove")} onclick={() => pgp.deletePublic(k.email)}><Trash2 size={14} /></Button>
				</li>
			{/each}
		</ul>
	{:else}
		<p class="lm-hint">{t("pgp.noPublicKeys")}</p>
	{/if}
	{#if mode === "importPublic"}
		<form class="lm-pgp__form" onsubmit={(e) => (e.preventDefault(), void importPublic())}>
			<Stack gap="5">
				<TextArea label={t("pgp.importPublic.label")} rows={6} bind:value={armored} spellcheck={false} />
				<div><Button variant="ghost" size="sm" onclick={() => fileInput?.click()}>
					{#snippet leading()}<Upload size={14} />{/snippet}
					{t("pgp.fromFile")}
				</Button></div>
				<Flex gap="2" justify="end">
					<Button variant="ghost" onclick={close}>{t("action.cancel")}</Button>
					<Button variant="filled" type="submit" loading={pgp.busy} disabled={!armored.trim()}>{t("pgp.import")}</Button>
				</Flex>
			</Stack>
		</form>
	{:else}
		<form class="lm-pgp__form" onsubmit={(e) => (e.preventDefault(), void lookup())}>
			<Stack gap="2">
				<TextField label={t("pgp.lookup")} description={t("pgp.lookup.hint")} type="email" bind:value={lookupEmail} autocomplete="off" />
				<div><Button variant="outlined" type="submit" loading={pgp.busy} disabled={!lookupEmail.trim()}>
					{#snippet leading()}<Search size={14} />{/snippet}
					{t("pgp.lookup.action")}
				</Button></div>
			</Stack>
		</form>
		<div>
			<Button variant="ghost" onclick={() => start("importPublic")}>
				{#snippet leading()}<Upload size={15} />{/snippet}
				{t("pgp.importPublic")}
			</Button>
		</div>
	{/if}
</FormSection>

<input bind:this={fileInput} type="file" accept=".asc,.gpg,.pgp,.key,application/pgp-keys" hidden onchange={readFile} />

<style>
	.lm-pgp__intro {
		margin: 0;
	}
	.lm-pgp__list {
		list-style: none;
		margin: 0;
		padding: 0;
		border: 1px solid var(--ca-edge-surface);
	}
	.lm-pgp__key {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--ca-space-2-5);
		padding: var(--ca-space-3) var(--ca-space-4);
		border-bottom: 1px solid var(--ca-edge-separator);
	}
	.lm-pgp__key:last-child {
		border-bottom: 0;
	}
	.lm-pgp__info {
		/* On a phone the buttons go under the key, not beside it. */
		flex: 1 1 12rem;
		min-width: 0;
		display: flex;
		flex-direction: column;
	}
	.lm-pgp__name {
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	.lm-pgp__fp {
		font-family: var(--ca-font-mono);
		overflow-wrap: anywhere;
	}
	.lm-pgp__form {
		max-width: var(--lm-form-w);
	}
</style>
