<script lang="ts">
	import { Button, FormSection, SettingItem, Switch } from "@codeatlasdev/ui";
	import { screener } from "../../state/screener.svelte";
	import { t } from "../../i18n/index.svelte";
	import { displayName } from "../../format";
	import type { ScreenedSender } from "../../types";

	$effect(() => {
		if (!screener.settings) void screener.load();
	});

	const newestFirst = (list: ScreenedSender[]) => [...list].sort((a, b) => b.at - a.at);
</script>

<FormSection title={t("screener.settings")} description={t("screener.settings.hint")} layout="list">
	<SettingItem label={t("screener.enable")} description={t("screener.enable.hint")}>
		<Switch checked={screener.enabled} disabled={!screener.settings} aria-label={t("screener.enable")} onchange={(v) => screener.setEnabled(v)} />
	</SettingItem>
</FormSection>
{#if screener.settings?.allowed.length}
	<FormSection title={t("screener.allowedList")} description={t("screener.allowedList.hint")} layout="list">
		{#each newestFirst(screener.settings.allowed) as sender (sender.email)}
			<SettingItem label={sender.name ? displayName(sender) : sender.email} description={sender.name ? sender.email : undefined}>
				<Button variant="ghost" size="sm" aria-label={t("screener.forget", { email: sender.email })} onclick={() => screener.forget(sender.email)}>{t("action.remove")}</Button>
			</SettingItem>
		{/each}
	</FormSection>
{/if}
{#if screener.settings?.blocked.length}
	<FormSection title={t("screener.blockedList")} description={t("screener.blockedList.hint")} layout="list">
		{#each newestFirst(screener.settings.blocked) as sender (sender.email)}
			<SettingItem label={sender.name ? displayName(sender) : sender.email} description={sender.name ? sender.email : undefined}>
				<Button variant="ghost" size="sm" aria-label={t("screener.unblock", { email: sender.email })} onclick={() => screener.forget(sender.email)}>{t("screener.unblockShort")}</Button>
			</SettingItem>
		{/each}
	</FormSection>
{/if}
