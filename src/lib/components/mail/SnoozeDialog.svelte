<script lang="ts">
	// labels-snooze-schedule: snoozes the selected messages (`B`, menus, palette).
	import { mail, type RowKey } from "../../state/mail.svelte";
	import { t } from "../../i18n/index.svelte";
	import { SNOOZE_PRESETS } from "../../timing";
	import WhenDialog from "./WhenDialog.svelte";

	let open = $state(false);
	let keys = $state<RowKey[]>([]);

	$effect(() => {
		const onOpen = () => {
			keys = mail.targets;
			if (keys.length) open = true;
		};
		window.addEventListener("lm:snooze", onOpen);
		return () => window.removeEventListener("lm:snooze", onOpen);
	});
</script>

<WhenDialog
	bind:open
	title={t("snooze.title", { n: keys.length })}
	notice={t("snooze.notice")}
	ids={SNOOZE_PRESETS}
	confirmLabel={t("snooze.action")}
	onpick={(at) => void mail.snooze(at, keys)}
/>
