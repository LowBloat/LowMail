<!--
	Rendered by the library's CommandPalette in the place of an item's icon.
	Besides the icon, it adds the command's group (while searching), unread
	count and shortcut; `order` moves those to the end of the row, after the
	label, so the palette keeps its own row markup and keyboard handling.
-->
<script lang="ts">
	import { Kbd, type IconComponent } from "@codeatlasdev/ui";
	import { shortcutLabel } from "../../app-menu";
	import { t } from "../../i18n/index.svelte";

	let {
		size = 14,
		class: className = "",
		icon: Icon,
		context,
		badge,
		hint,
	}: {
		size?: number | string;
		class?: string;
		icon?: IconComponent;
		context?: string;
		badge?: number;
		hint?: string;
	} = $props();
</script>

{#if Icon}<Icon {size} class={className} />{:else}<span class="lm-cmd-blank {className}" aria-hidden="true"></span>{/if}
{#if context}<span class="lm-cmd-end lm-cmd-context" aria-hidden="true">{context}</span>{/if}
{#if badge}<span class="lm-cmd-end lm-cmd-badge" aria-hidden="true">{badge > 999 ? "999+" : badge}</span><span class="ca-sr-only">{t("palette.unread", { n: badge })}, </span>{/if}
{#if hint}<span class="lm-cmd-end" aria-hidden="true"><Kbd>{shortcutLabel(hint)}</Kbd></span>{/if}

<style>
	.lm-cmd-blank {
		display: inline-block;
		width: var(--lm-icon);
		flex-shrink: 0;
	}
	/* After the label (the row is a flex box whose other children keep order 0). */
	.lm-cmd-end {
		order: 1;
		flex-shrink: 0;
		display: inline-flex;
		align-items: center;
	}
	.lm-cmd-context {
		color: var(--ca-text-hint);
		font-size: var(--ca-font-size-caption);
	}
	.lm-cmd-badge {
		min-width: var(--lm-icon);
		justify-content: center;
		padding: 0 var(--ca-space-1-5);
		background: var(--ca-brand-fill);
		color: var(--ca-brand-contrast);
		font-size: var(--ca-font-size-micro);
		font-weight: 700;
		line-height: var(--lm-icon);
	}
</style>
