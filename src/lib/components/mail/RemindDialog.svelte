<script lang="ts">
	// unified-followup: "Remind me about this" on the selected or open
	// messages (menus, palette): they come back in the Follow up list at the
	// time picked, without moving.
	import { followups } from "../../state/followups.svelte";
	import { mail, type RowKey } from "../../state/mail.svelte";
	import { t } from "../../i18n/index.svelte";
	import { FOLLOW_UP_PRESETS } from "../../followup";
	import WhenDialog from "./WhenDialog.svelte";

	let open = $state(false);
	let keys = $state<RowKey[]>([]);

	$effect(() => {
		const onOpen = () => {
			keys = mail.targets;
			if (keys.length) open = true;
		};
		window.addEventListener("lm:remind", onOpen);
		return () => window.removeEventListener("lm:remind", onOpen);
	});
</script>

<WhenDialog
	bind:open
	title={t("followup.remindTitle", { n: keys.length })}
	description={t("followup.remindHint")}
	notice={followups.rule}
	ids={FOLLOW_UP_PRESETS}
	confirmLabel={t("followup.set")}
	onpick={(at) => void followups.remind(at, keys)}
/>
