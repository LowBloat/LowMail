<script lang="ts">
	// labels-snooze-schedule: the labels under the folders. A click shows the
	// labelled messages of every folder; the menu edits or deletes a label.
	import { DropdownMenu, DropdownMenuItem, DropdownMenuSeparator } from "@codeatlasdev/ui";
	import { Ellipsis, Plus } from "@lucide/svelte";
	import { labels } from "../../state/labels.svelte";
	import { mail, parseKey } from "../../state/mail.svelte";
	import { t } from "../../i18n/index.svelte";
	import { quoteValue } from "../../search-query";
	import type { Label } from "../../types";

	let { onnavigate }: { onnavigate?: () => void } = $props();
	let menu = $state<{ label: Label; x: number; y: number } | null>(null);
	let dropTarget = $state<string | null>(null);

	/** The label the list shows now, if any. */
	const active = $derived.by(() => {
		const q = mail.query.trim().toLowerCase();
		return q ? labels.list.find((l) => q === `label:${quoteValue(l.name)} in:all`.toLowerCase()) : undefined;
	});

	function show(l: Label) {
		if (!labels.show(l).length) onnavigate?.();
	}

	function onKey(e: KeyboardEvent, l: Label) {
		if (e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey)) {
			e.preventDefault();
			const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
			menu = { label: l, x: r.left + r.width / 2, y: r.bottom };
		} else if (e.key === "F2") {
			e.preventDefault();
			labels.editing = { ...l };
		} else if (e.key === "Delete") {
			e.preventDefault();
			void labels.remove(l);
		}
	}

	// Messages dragged from the list get the label.
	function onDragOver(e: DragEvent, l: Label) {
		if (!e.dataTransfer?.types.includes("application/x-lowmail-keys")) return;
		e.preventDefault();
		e.dataTransfer.dropEffect = "link";
		dropTarget = l.id;
	}

	function onDrop(e: DragEvent, l: Label) {
		dropTarget = null;
		const data = e.dataTransfer?.getData("application/x-lowmail-keys");
		if (!data) return;
		e.preventDefault();
		const keys: string[] = JSON.parse(data).filter((k: string) => parseKey(k).folder);
		// These are the open account's labels (unified-followup: not for another account's messages).
		if (mail.accountOf(keys) !== null) return;
		void mail.setLabels(keys, [l.keyword], []);
	}
</script>

{#if labels.loaded}
	<div class="lm-labels-head">
		<h2 class="lm-labels-head__title" id="lm-labels">{t("labels.title")}</h2>
		<button
			type="button"
			class="lm-labels-head__add"
			title={labels.canCreate ? t("labels.new") : t("labels.cannotCreate")}
			aria-label={t("labels.new")}
			disabled={!labels.canCreate}
			onclick={() => labels.startCreate()}
		>
			<Plus size={14} />
		</button>
	</div>
	{#if !labels.canCreate}
		<p class="lm-hint lm-labels-note">{t("labels.cannotCreate")}</p>
	{/if}
	<ul class="lm-labels-list" aria-labelledby="lm-labels">
		{#each labels.list as l (l.id)}
			<li class="lm-labels-row" class:lm-labels-row--active={active?.id === l.id} class:lm-labels-row--drop={dropTarget === l.id}>
				<button
					type="button"
					class="lm-labels-row__run"
					aria-current={active?.id === l.id ? "true" : undefined}
					onclick={() => show(l)}
					onkeydown={(e) => onKey(e, l)}
					oncontextmenu={(e) => (e.preventDefault(), (menu = { label: l, x: e.clientX, y: e.clientY }))}
					ondragover={(e) => onDragOver(e, l)}
					ondragleave={() => dropTarget === l.id && (dropTarget = null)}
					ondrop={(e) => onDrop(e, l)}
				>
					<span class="lm-labels-row__twisty"></span>
					<span class="lm-label-dot" data-color={l.color}></span>
					<span class="lm-labels-row__name lm-ellipsis">{l.name}</span>
				</button>
				<DropdownMenu align="end">
					{#snippet triggerChild(props)}
						<button {...props} type="button" class="lm-labels-row__twisty lm-labels-row__more" aria-label={t("labels.actions", { name: l.name })}>
							<Ellipsis size={14} />
						</button>
					{/snippet}
					{@render items(l)}
				</DropdownMenu>
			</li>
		{/each}
	</ul>
{/if}

{#snippet items(l: Label)}
	<DropdownMenuItem onclick={() => show(l)}>{t("labels.show")}</DropdownMenuItem>
	<DropdownMenuItem onclick={() => (labels.editing = { ...l })}>{t("labels.edit")}</DropdownMenuItem>
	<DropdownMenuSeparator />
	<DropdownMenuItem variant="destructive" onclick={() => labels.remove(l)}>{t("action.delete")}</DropdownMenuItem>
{/snippet}

{#if menu}
	<!-- "?.": a menu that closes reads where it was, to give the focus back. -->
	<DropdownMenu open anchor={{ x: menu?.x ?? 0, y: menu?.y ?? 0 }} onOpenChange={(o) => !o && (menu = null)}>
		{@render items(menu.label)}
	</DropdownMenu>
{/if}

<style>
	.lm-labels-head {
		display: flex;
		align-items: center;
		margin: var(--ca-space-2) 0 0;
		padding: var(--ca-space-2) var(--ca-space-2) 0 var(--ca-space-4);
		border-top: 1px solid var(--ca-edge-separator);
	}
	.lm-labels-head__title {
		flex: 1;
		margin: 0;
		font-size: var(--ca-font-size-caption);
		font-weight: 600;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--ca-text-secondary);
	}
	.lm-labels-head__add {
		width: var(--lm-tool-sm);
		height: var(--lm-tool-sm);
		display: grid;
		place-items: center;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-labels-head__add:hover:not(:disabled) {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-labels-head__add:disabled {
		opacity: 0.5;
		cursor: not-allowed;
	}
	.lm-labels-note {
		margin: 0;
		padding: var(--ca-space-1) var(--ca-space-4) 0;
	}
	.lm-labels-list {
		list-style: none;
		margin: 0;
		padding: var(--ca-space-2) 0;
	}
	.lm-labels-row {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2-5);
		height: var(--lm-nav-row);
		padding: 0 var(--ca-space-3-5) 0 var(--ca-space-2);
		color: var(--ca-text-secondary);
	}
	.lm-labels-row:hover {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-labels-row--active {
		background: var(--ca-surface-base);
		color: var(--ca-text-primary);
		font-weight: 600;
		box-shadow: inset var(--lm-accent) 0 0 var(--lm-signal);
	}
	.lm-labels-row--drop {
		background: var(--lm-row-open);
		outline: 1px dashed var(--ca-edge-boundary);
		outline-offset: -2px;
	}
	.lm-labels-row__run {
		flex: 1;
		min-width: 0;
		align-self: stretch;
		display: flex;
		align-items: center;
		gap: var(--ca-space-2-5);
		padding: 0;
		border: 0;
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.lm-labels-row__twisty {
		width: var(--lm-icon);
		height: var(--lm-icon);
		flex-shrink: 0;
		display: grid;
		place-items: center;
		padding: 0;
		border: 0;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}
	.lm-labels-row__name {
		flex: 1;
	}
	.lm-labels-row__more {
		opacity: 0;
	}
	.lm-labels-row:hover .lm-labels-row__more,
	.lm-labels-row:focus-within .lm-labels-row__more,
	.lm-labels-row__more[aria-expanded="true"] {
		opacity: 1;
	}
</style>
