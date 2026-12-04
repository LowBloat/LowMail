<script lang="ts">
	// Shown when the webmail opened (from the service worker's copy) but its
	// server cannot be reached; it tries again when the network comes back.
	import { onMount } from "svelte";
	import { Button, EmptyState } from "@codeatlasdev/ui";
	import { WifiOff } from "@lucide/svelte";
	import { app } from "../state/app.svelte";
	import { t } from "../i18n/index.svelte";

	let trying = $state(false);

	async function retry() {
		if (trying) return;
		trying = true;
		try {
			await app.init();
		} finally {
			trying = false;
		}
	}

	onMount(() => {
		const online = () => void retry();
		window.addEventListener("online", online);
		return () => window.removeEventListener("online", online);
	});
</script>

<div class="lm-offline" role="alert">
	<EmptyState icon={WifiOff} variant="hero" headingLevel={2} title={t("offline.title")} description={t("offline.body")}>
		{#snippet actions()}<Button variant="filled" loading={trying} onclick={retry}>{t("action.retry")}</Button>{/snippet}
	</EmptyState>
</div>

<style>
	.lm-offline {
		flex: 1;
		display: grid;
		place-items: center;
		padding: var(--ca-space-6);
	}
</style>
