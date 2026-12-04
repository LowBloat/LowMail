<script lang="ts">
	// labels-snooze-schedule: creates a label or renames and recolours one.
	import { Button, Dialog, Row, SwatchGroup, TextField } from "@codeatlasdev/ui";
	import { focusTextField } from "@codeatlasdev/ui/actions";
	import { labels } from "../../state/labels.svelte";
	import { mail } from "../../state/mail.svelte";
	import { t } from "../../i18n/index.svelte";
	import { LABEL_COLORS, type LabelColor } from "../../types";

	let name = $state("");
	let color = $state<LabelColor>(LABEL_COLORS[0]);
	let saving = $state(false);
	let input = $state<HTMLInputElement | null>(null);

	const editing = $derived(labels.editing);
	const isNew = $derived(!editing?.id);
	const swatches = $derived(LABEL_COLORS.map((c) => ({ value: c, label: t(`labels.color.${c}`), color: `var(--lm-label-${c})` })));

	$effect(() => {
		if (editing) {
			name = editing.name ?? "";
			// A new label takes the next colour, so neighbours differ.
			color = editing.color ?? LABEL_COLORS[labels.list.length % LABEL_COLORS.length];
		}
	});

	$effect(() => {
		const el = input;
		if (el) requestAnimationFrame(() => focusTextField(el));
	});

	function close() {
		labels.editing = null;
		labels.applyTo = [];
	}

	async function submit(e?: SubmitEvent) {
		e?.preventDefault();
		if (!name.trim() || saving || !editing) return;
		saving = true;
		const saved = await labels.save({ id: editing.id ?? "", name: name.trim(), color });
		saving = false;
		if (!saved) return;
		const keys = labels.applyTo;
		close();
		if (keys.length) void mail.setLabels(keys, [saved.keyword], []);
	}
</script>

{#if editing}
	<Dialog open title={isNew ? t("labels.newTitle") : t("labels.editTitle")} size="sm" onOpenChange={(o) => !o && close()}>
		<form id="lm-label-form" class="lm-label-form" onsubmit={submit}>
			<TextField label={t("labels.name")} bind:value={name} bind:ref={input} maxlength={60} />
			<div class="lm-label-form__colors">
				<span class="lm-label-form__caption">{t("labels.colour")}</span>
				<SwatchGroup items={swatches} value={color} onchange={(v) => (color = v as LabelColor)} aria-label={t("labels.colour")} />
			</div>
			<p class="lm-label-form__preview"><span class="lm-label" data-color={color}>{name.trim() || t("labels.name")}</span></p>
		</form>
		{#snippet actions()}
			<Row gap={8} justify="flex-end">
				<Button variant="ghost" onclick={close}>{t("action.cancel")}</Button>
				<Button variant="filled" loading={saving} disabled={!name.trim()} onclick={() => submit()}>{isNew ? t("action.create") : t("action.save")}</Button>
			</Row>
		{/snippet}
	</Dialog>
{/if}

<style>
	.lm-label-form {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-4);
	}
	.lm-label-form__colors {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-2);
	}
	.lm-label-form__caption {
		font-weight: 600;
	}
	.lm-label-form__preview {
		margin: 0;
	}
</style>
