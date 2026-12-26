<script lang="ts">
	// dav: calendars and contacts on a CalDAV/CardDAV server: the server and
	// user name (the mail password is used), the address book the contacts
	// sync with, the calendars shown and where new events go.
	import { Alert, Button, FormSection, Flex, Select, SettingItem, Spinner, Stack, Switch, TextField, toast } from "@codeatlasdev/ui";
	import { RefreshCw } from "@lucide/svelte";
	import { onMount } from "svelte";
	import type { DavSettings } from "../../dav";
	import { fullDate } from "../../format";
	import { errorDetail, errorText, t } from "../../i18n/index.svelte";
	import { dav } from "../../state/dav.svelte";

	let enabled = $state(false);
	let url = $state("");
	let username = $state("");
	let saving = $state(false);
	let loaded = $state(false);

	const status = $derived(dav.status);

	function fill() {
		if (!status) return;
		enabled = status.enabled;
		url = status.settings.url;
		username = status.settings.username;
	}

	onMount(async () => {
		await dav.load();
		fill();
		loaded = true;
	});

	async function apply(change: Partial<DavSettings>, sync = false) {
		if (!status) return;
		saving = true;
		try {
			await dav.configure({ ...status.settings, ...change });
			if (sync && dav.enabled) await dav.sync(true);
		} catch (e) {
			toast.error(errorText(e), { description: errorDetail(e) });
		} finally {
			saving = false;
		}
	}

	/** The server, the user name and the switch, then a first sync. */
	async function save() {
		await apply({ enabled, url: url.trim(), username: username.trim() }, true);
		fill();
	}

	function toggleCalendar(href: string, shown: boolean) {
		if (!status) return;
		const hidden = status.settings.hiddenCalendars.filter((h) => h !== href);
		void apply({ hiddenCalendars: shown ? hidden : [...hidden, href] }, true);
	}

	const books = $derived((status?.addressBooks ?? []).map((b) => ({ value: b.href, label: b.name })));
	const writable = $derived((status?.calendars ?? []).filter((c) => !c.readonly && c.shown).map((c) => ({ value: c.href, label: c.name })));
	const serverHint = $derived(status?.serverUrl ? t("dav.urlHintServer") : t("dav.urlHint"));
</script>

<h2>{t("dav.settings")}</h2>
<p class="lm-muted">{t("dav.intro")}</p>

{#if !loaded && !status}
	<Spinner size={22} label={t("app.loading")} />
{:else if !status?.available}
	<Alert severity="info">{t("dav.unavailable")}</Alert>
{:else}
	<FormSection layout="stack">
		<Stack gap="5">
			<Switch label={t("dav.enable")} bind:checked={enabled} />
			<TextField
				label={t("dav.url")}
				description={serverHint}
				placeholder={status.serverUrl ?? "https://dav.example.com/"}
				type="url"
				autocomplete="off"
				spellcheck={false}
				bind:value={url}
			/>
			<TextField label={t("dav.username")} description={t("dav.usernameHint")} placeholder={status.defaultUsername} autocomplete="off" spellcheck={false} bind:value={username} />
			<Flex justify="end" gap="2">
				<Button variant="filled" loading={saving} onclick={save}>{t("action.save")}</Button>
			</Flex>
		</Stack>
	</FormSection>

	{#if status.enabled}
		<FormSection title={t("dav.state")} layout="list">
			<SettingItem
				label={status.error ? t("dav.lastSyncFailed") : status.lastSync ? t("dav.lastSync", { when: fullDate(status.lastSync) }) : t("dav.neverSynced")}
				description={status.error ? errorText(status.error) : status.conflicts ? t("dav.conflicts", { n: status.conflicts }) : t("dav.cards", { n: status.cards })}
			>
				<Button size="sm" variant="outlined" loading={dav.syncing} onclick={() => dav.sync(true)}>
					{#snippet leading()}<RefreshCw size={14} />{/snippet}
					{t("dav.syncNow")}
				</Button>
			</SettingItem>
		</FormSection>

		{#if status.addressBooks.length}
			<FormSection title={t("dav.contacts")} description={t("dav.contactsHint")} layout="list">
				<SettingItem label={t("dav.addressBook")}>
					<Select aria-label={t("dav.addressBook")} size="sm" value={status.linkedBook ?? status.addressBooks[0].href} options={books} disabled={saving} onchange={(v) => apply({ addressBook: v }, true)} />
				</SettingItem>
			</FormSection>
		{/if}

		{#if status.calendars.length}
			<FormSection title={t("dav.calendars")} description={t("dav.calendarsHint")} layout="list">
				{#each status.calendars as c (c.href)}
					<SettingItem label={c.name} description={c.readonly ? t("dav.readonly") : undefined}>
						<span class="lm-dav__swatch" style={c.color ? `--lm-event: ${c.color}` : undefined} aria-hidden="true"></span>
						<Switch checked={c.shown} disabled={saving} aria-label={t("dav.showCalendar", { name: c.name })} onchange={(on) => toggleCalendar(c.href, on)} />
					</SettingItem>
				{/each}
				{#if writable.length}
					<SettingItem label={t("dav.defaultCalendar")} description={t("dav.defaultCalendarHint")}>
						<Select
							aria-label={t("dav.defaultCalendar")}
							size="sm"
							value={writable.some((w) => w.value === status.settings.defaultCalendar) ? status.settings.defaultCalendar! : writable[0].value}
							options={writable}
							disabled={saving}
							onchange={(v) => apply({ defaultCalendar: v })}
						/>
					</SettingItem>
				{/if}
			</FormSection>
		{/if}
	{/if}
{/if}

<style>
	.lm-dav__swatch {
		display: inline-block;
		margin-right: var(--ca-space-3);
		width: var(--lm-dot);
		height: var(--lm-dot);
		background: var(--lm-event, var(--lm-signal));
	}
</style>
