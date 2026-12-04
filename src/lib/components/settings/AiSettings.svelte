<script lang="ts">
	import { Alert, Button, FormSection, Row, Select, Spinner, Stack, Switch, TextField, toast } from "@codeatlasdev/ui";
	import { ShieldCheck } from "@lucide/svelte";
	import { onMount } from "svelte";
	import type { AiProvider } from "../../ai";
	import { errorDetail, errorText, t } from "../../i18n/index.svelte";
	import { ai } from "../../state/ai.svelte";

	let enabled = $state(false);
	let provider = $state<AiProvider>("anthropic");
	let model = $state("");
	let baseUrl = $state("");
	/** A new key typed by the user; the saved one never comes back here. */
	let apiKey = $state("");
	let replacing = $state(false);
	let saving = $state(false);
	let error = $state<string | null>(null);
	let detail = $state<string | null>(null);
	let loaded = $state(false);

	function fill() {
		const v = ai.view;
		if (!v) return;
		enabled = v.enabled;
		provider = v.provider === "server" && !v.server ? "anthropic" : v.provider;
		model = v.model;
		baseUrl = v.baseUrl;
		apiKey = "";
		replacing = false;
	}

	onMount(async () => {
		await ai.load();
		fill();
		loaded = true;
	});

	const view = $derived(ai.view);
	const providers = $derived([
		...(view?.server ? [{ value: "server", label: t("ai.provider.server", { model: view.server.model || view.defaultModel }) }] : []),
		{ value: "anthropic", label: t("ai.provider.anthropic") },
		{ value: "openai", label: t("ai.provider.openai") },
	]);
	const ownKey = $derived(provider !== "server");
	/** The saved key is only sent where it was saved for: another provider
	 * or address needs its own. */
	const moved = $derived(!!view && (provider !== view.provider || baseUrl.trim().replace(/\/+$/, "") !== view.baseUrl));
	const askKey = $derived(ownKey && (!view?.keySaved || replacing || moved));

	async function save(removeKey = false) {
		saving = true;
		error = detail = null;
		try {
			await ai.save({ enabled, provider, model, baseUrl }, ownKey && askKey && apiKey.trim() ? apiKey : null, removeKey);
			fill();
			toast.success(t(removeKey ? "ai.keyRemoved" : "ai.saved"));
		} catch (e) {
			error = errorText(e);
			detail = errorDetail(e) ?? null;
		} finally {
			saving = false;
		}
	}
</script>

<h2>{t("ai.settings")}</h2>
<p class="lm-muted lm-intro">{t("ai.intro")}</p>

{#if !loaded && !view}
	<Spinner size={22} label={t("app.loading")} />
{:else if !view?.available}
	<Alert severity="info">{t("ai.unavailable")}</Alert>
{:else}
	<FormSection layout="stack">
		<Stack gap={12}>
			<Switch label={t("ai.enable")} bind:checked={enabled} />
			<Select label={t("ai.provider")} value={provider} options={providers} onchange={(v) => (provider = v as AiProvider)} />
			{#if provider === "server"}
				<p class="lm-hint">{t("ai.serverHint")}</p>
			{:else}
				<TextField
					label={t("ai.model")}
					description={provider === "anthropic" ? t("ai.modelHint", { model: view.defaultModel }) : undefined}
					placeholder={provider === "anthropic" ? view.defaultModel : ""}
					autocomplete="off"
					spellcheck={false}
					bind:value={model}
				/>
				<TextField
					label={t(provider === "openai" ? "ai.baseUrl" : "ai.baseUrlOptional")}
					description={t(provider === "openai" ? "ai.baseUrlHint" : "ai.anthropicUrlHint")}
					placeholder={provider === "openai" ? "https://api.example.com/v1" : "https://api.anthropic.com"}
					type="url"
					autocomplete="off"
					spellcheck={false}
					bind:value={baseUrl}
				/>
				{#if !askKey}
					<Row gap={8} align="center" wrap>
						<span class="lm-key"><ShieldCheck size={16} aria-hidden="true" />{t("ai.keySaved")}</span>
						<Button size="sm" variant="outlined" onclick={() => (replacing = true)}>{t("ai.keyReplace")}</Button>
						<Button size="sm" variant="ghost" disabled={saving} onclick={() => save(true)}>{t("ai.keyRemove")}</Button>
					</Row>
				{:else}
					<TextField
						label={t("ai.apiKey")}
						description={view.keySaved && moved ? t("ai.keyElsewhere") : t(provider === "openai" ? "ai.apiKeyOptional" : "ai.apiKeyHint")}
						type="password"
						revealable
						autocomplete="off"
						spellcheck={false}
						bind:value={apiKey}
					/>
				{/if}
			{/if}
			<Alert severity="info" title={t("ai.privacyTitle")}>{t("ai.privacy")}</Alert>
			{#if error}<Alert severity="error" title={error}>{detail}</Alert>{/if}
			<Row justify="flex-end" gap={8}>
				{#if replacing}<Button variant="ghost" onclick={() => ((replacing = false), (apiKey = ""))}>{t("action.cancel")}</Button>{/if}
				<Button variant="filled" loading={saving} onclick={() => save()}>{t("action.save")}</Button>
			</Row>
		</Stack>
	</FormSection>
{/if}

<style>
	.lm-intro {
		margin: -10px 0 0;
	}
	.lm-key {
		display: inline-flex;
		align-items: center;
		gap: var(--ca-space-2);
		color: var(--ca-text-secondary);
	}
</style>
