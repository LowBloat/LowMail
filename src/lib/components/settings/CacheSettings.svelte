<script lang="ts">
	import { Button, FormSection, Select, SettingItem, Switch } from "@codeatlasdev/ui";
	import { isDesktop } from "../../api";
	import { cache } from "../../state/cache.svelte";
	import { t } from "../../i18n/index.svelte";
	import { size } from "../../format";

	$effect(() => {
		void cache.load();
	});

	const SIZES = [100, 250, 500, 1000, 2000, 5000, 10000];
	const status = $derived(cache.status);
	const sizes = $derived(
		[...new Set([...SIZES, status?.maxMb ?? 500])].sort((a, b) => a - b).map((mb) => ({ value: String(mb), label: size(mb * 1024 * 1024) })),
	);
	const hint = $derived(isDesktop ? t("cache.keep.hint") : status?.wipedOnClose ? t("cache.keepWeb.session") : t("cache.keepWeb.hint"));
</script>

{#if status?.available}
	<FormSection title={t("cache.title")} description={t("cache.description")} layout="list">
		<SettingItem label={isDesktop ? t("cache.keep") : t("cache.keepWeb")} description={hint}>
			<Switch
				checked={status.enabled}
				disabled={cache.busy}
				aria-label={isDesktop ? t("cache.keep") : t("cache.keepWeb")}
				onchange={(on) => cache.configure({ enabled: on })}
			/>
		</SettingItem>
		{#if status.enabled}
			<SettingItem label={t("cache.size")} description={t("cache.size.hint")}>
				<Select aria-label={t("cache.size")} size="sm" value={String(status.maxMb)} options={sizes} onchange={(v) => cache.configure({ maxMb: Number(v) })} />
			</SettingItem>
			<SettingItem
				label={t("cache.usage")}
				description={t("cache.usage.detail", { messages: status.messages, bodies: status.bodies, size: size(status.usedBytes) })}
			>
				<Button variant="outlined" size="sm" disabled={cache.busy} aria-label={t("cache.clear")} onclick={() => cache.clear()}>{t("cache.clear")}</Button>
			</SettingItem>
		{/if}
	</FormSection>
{/if}
