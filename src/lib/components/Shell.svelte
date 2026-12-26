<script lang="ts" module>
	/** Startup mailto: links are handled once, not again after switching accounts. */
	let startupHandled = false;
</script>

<script lang="ts">
	import { onDestroy } from "svelte";
	import { Avatar, DropdownMenu, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, Tooltip } from "@codeatlasdev/ui";
	import { ArrowUpCircle, CalendarDays, Check, Command, LogOut, Mail, Plus, Settings, SquarePen, UserRound, WifiOff } from "@lucide/svelte";
	import { desktop, isDesktop } from "../api";
	import { listen } from "../host";
	import { app, type View } from "../state/app.svelte";
	import { compose } from "../state/compose.svelte";
	import { dav } from "../state/dav.svelte";
	import { updates } from "../state/updates.svelte";
	import { mail } from "../state/mail.svelte";
	import { palette } from "../state/palette.svelte";
	import { t } from "../i18n/index.svelte";
	import { initials } from "../format";
	import { IS_MAC, shortcutLabel } from "../app-menu";
	import { go, switchAccount } from "../navigation";
	import { handleShortcut, isPaletteKey, keepsCtrlK, modalOpen } from "../shortcuts";
	import MailView from "./mail/MailView.svelte";
	import ContactsView from "./contacts/ContactsView.svelte";
	import AgendaView from "./agenda/AgendaView.svelte";
	import SettingsView from "./settings/SettingsView.svelte";
	import ShortcutsDialog from "./ShortcutsDialog.svelte";
	import Palette from "./palette/Palette.svelte";
	import OutboxSnackbar from "./compose/OutboxSnackbar.svelte";
	import PgpUnlockDialog from "./PgpUnlockDialog.svelte";

	let showShortcuts = $state(false);

	const items: { view: View; label: string; icon: typeof Mail }[] = $derived([
		{ view: "mail", label: t("nav.mail"), icon: Mail },
		// dav: the calendars, when this server offers them
		...(dav.available ? [{ view: "agenda" as const, label: t("agenda.title"), icon: CalendarDays }] : []),
		{ view: "contacts", label: t("nav.contacts"), icon: UserRound },
		{ view: "settings", label: t("nav.settings"), icon: Settings },
	]);

	const paletteLabel = $derived(`${t("palette.open")} (${shortcutLabel("Ctrl+K")})`);

	function onKeydown(e: KeyboardEvent) {
		if (isPaletteKey(e)) {
			// Text fields and the editor keep Ctrl+K; another dialog keeps the keyboard.
			if (e.defaultPrevented || keepsCtrlK(e.target) || (!palette.open && modalOpen())) return;
			e.preventDefault();
			palette.toggle();
			return;
		}
		if (e.key === "?" && !isTyping(e)) {
			e.preventDefault();
			showShortcuts = true;
			return;
		}
		handleShortcut(e);
	}

	function isTyping(e: KeyboardEvent) {
		const el = e.target as HTMLElement | null;
		return !!el?.closest("input, textarea, select, [contenteditable=''], [contenteditable='true']");
	}

	$effect(() => {
		const show = () => (showShortcuts = true);
		window.addEventListener("lm:shortcuts", show);
		return () => window.removeEventListener("lm:shortcuts", show);
	});

	// Desktop: mailto: links from other apps open the editor.
	$effect(() => {
		if (!isDesktop) return;
		let unlisten: (() => void) | undefined;
		const open = (url: string) => /^mailto:/i.test(url) && void compose.mailto(url);
		void (async () => {
			// Listening first: the backend sends addresses as events from the
			// moment it was asked for the ones that came before.
			unlisten = await listen<string>("open-url", open);
			if (!startupHandled) {
				startupHandled = true;
				for (const url of await desktop.invoke<string[]>("startup_urls").catch(() => [] as string[])) open(url);
			}
		})();
		return () => unlisten?.();
	});

	onDestroy(() => mail.stop());
</script>

<svelte:window onkeydown={onKeydown} />

<div class="lm-shell">
	<nav class="lm-rail" aria-label={t("nav.label")}>
		{#if !isDesktop}
			<img class="lm-rail__logo" src="./favicon.svg" alt={app.productName} width="28" height="28" />
		{/if}
		<Tooltip content={`${t("action.compose")} (C)`} side="right">
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-rail__compose" aria-label={t("action.compose")} onclick={() => (compose.active ? compose.show() : compose.open("new"))}>
					<SquarePen size={18} />
				</button>
			{/snippet}
		</Tooltip>
		<Tooltip content={paletteLabel} side="right">
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-rail__item" aria-label={t("palette.open")} aria-keyshortcuts={IS_MAC ? "Meta+K" : "Control+K"} onclick={() => palette.show()}>
					<Command size={18} />
				</button>
			{/snippet}
		</Tooltip>
		{#each items as item (item.view)}
			<Tooltip content={item.label} side="right">
				{#snippet triggerChild(props)}
					<button
						{...props}
						type="button"
						class="lm-rail__item"
						class:lm-rail__item--active={app.view === item.view}
						aria-label={item.label}
						aria-current={app.view === item.view ? "page" : undefined}
						onclick={() => go(item.view)}
					>
						<item.icon size={19} />
						<!-- unified-followup: the unread mail of every account watched -->
						{#if item.view === "mail" && mail.allUnread > 0}
							<span class="lm-rail__badge">{mail.allUnread > 99 ? "99+" : mail.allUnread}</span>
						{/if}
					</button>
				{/snippet}
			</Tooltip>
		{/each}
		<div class="lm-spacer"></div>
		{#if updates.offered}
			<Tooltip content={updates.label} side="right">
				{#snippet triggerChild(props)}
					<button {...props} type="button" class="lm-rail__item lm-rail__update" aria-label={updates.label} onclick={() => (updates.dialogOpen = true)}>
						<ArrowUpCircle size={19} />
					</button>
				{/snippet}
			</Tooltip>
		{/if}
		{#if !app.online}
			<Tooltip content={t("status.offline")} side="right">
				{#snippet triggerChild(props)}
					<span {...props} class="lm-rail__offline" role="status" aria-label={t("status.offline")}><WifiOff size={16} /></span>
				{/snippet}
			</Tooltip>
		{/if}
		<DropdownMenu side="right" align="end">
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-rail__account" aria-label={t("account.menu")}>
					<Avatar size="sm" fallback={initials({ email: app.account?.email ?? "", name: app.defaultIdentity?.name })} alt="" decorative />
				</button>
			{/snippet}
			<DropdownMenuLabel>{app.account?.email}</DropdownMenuLabel>
			{#if isDesktop}
				<DropdownMenuSeparator />
				{#each app.accounts as acc (acc.id)}
					<DropdownMenuItem onclick={() => switchAccount(acc.id)}>
						{#snippet icon()}{#if acc.id === app.account?.id}<Check size={14} />{:else}<span class="lm-icon-gap"></span>{/if}{/snippet}
						{acc.label || acc.email}
					</DropdownMenuItem>
				{/each}
				<DropdownMenuItem onclick={() => (app.editingAccount = null)}>
					{#snippet icon()}<Plus size={14} />{/snippet}
					{t("account.add")}
				</DropdownMenuItem>
			{/if}
			<DropdownMenuSeparator />
			<!-- After the menu closed and gave the focus back to its trigger (still in
			     this tap), so the keyboard primed by `show` keeps the focus on phones. -->
			<DropdownMenuItem onclick={() => queueMicrotask(() => palette.show())}>{t("palette.open")}</DropdownMenuItem>
			<DropdownMenuItem onclick={() => (showShortcuts = true)}>{t("shortcuts.title")}</DropdownMenuItem>
			{#if !isDesktop}
				<DropdownMenuItem onclick={() => app.signOut()}>
					{#snippet icon()}<LogOut size={14} />{/snippet}
					{t("account.signOut")}
				</DropdownMenuItem>
			{/if}
		</DropdownMenu>
	</nav>

	<div class="lm-view">
		{#if app.view === "mail"}
			<MailView />
		{:else if app.view === "agenda"}
			<AgendaView />
		{:else if app.view === "contacts"}
			<ContactsView />
		{:else}
			<SettingsView />
		{/if}
	</div>
</div>

<ShortcutsDialog bind:open={showShortcuts} />
<Palette />
<OutboxSnackbar />
<PgpUnlockDialog />

<style>
	.lm-shell {
		flex: 1;
		min-height: 0;
		display: flex;
	}
	.lm-rail {
		width: var(--lm-rail-w);
		flex-shrink: 0;
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: var(--ca-space-1-5);
		padding: var(--ca-space-3-5) 0;
		background: var(--ca-surface-sunken);
		border-right: 1px solid var(--ca-edge-separator);
	}
	.lm-rail__logo {
		margin-bottom: var(--ca-space-2);
	}
	.lm-rail__compose,
	.lm-rail__item,
	.lm-rail__account {
		position: relative;
		width: var(--lm-rail-item);
		height: var(--lm-rail-item);
		display: grid;
		place-items: center;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-rail__compose {
		background: var(--ca-brand-fill);
		color: var(--ca-brand-contrast);
		margin-bottom: var(--ca-space-2-5);
	}
	.lm-rail__compose:hover {
		background: var(--ca-brand-fill-hover);
	}
	.lm-rail__item:hover,
	.lm-rail__account:hover {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-rail__item--active {
		color: var(--ca-text-primary);
		background: var(--ca-surface-base);
		box-shadow: inset var(--lm-accent) 0 0 var(--lm-signal);
	}
	.lm-rail__badge {
		position: absolute;
		top: 1px;
		left: calc(50% + var(--ca-space-0-5));
		min-width: var(--lm-icon);
		height: var(--lm-icon);
		padding: 0 var(--ca-space-1-5);
		box-sizing: border-box;
		background: var(--ca-brand-fill);
		color: var(--ca-brand-contrast);
		font-size: var(--ca-font-size-micro);
		font-weight: 750;
		line-height: var(--lm-icon);
		text-align: center;
		pointer-events: none;
	}
	.lm-rail__update {
		color: var(--ca-brand-text);
	}
	.lm-rail__offline {
		color: var(--lm-danger);
		padding: var(--ca-space-2);
	}
	.lm-view {
		flex: 1;
		min-width: 0;
		display: flex;
	}
	.lm-icon-gap {
		display: inline-block;
		width: var(--ca-space-4-5);
	}
	@media (max-width: 599.98px) {
		.lm-rail {
			--lm-rail-w: 46px;
		}
	}
</style>
