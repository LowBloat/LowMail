<script lang="ts">
	import { onMount } from "svelte";
	import { DropdownMenuCheckboxItem, DropdownMenuItem, DropdownMenuSeparator, Menubar, MenubarMenu, toast } from "@codeatlasdev/ui";
	import { TitleRow } from "@codeatlasdev/ui/window";
	import { IS_MAC, isSeparator, setNativeAppMenu } from "../../app-menu";
	import { exitApp, windowOs } from "../../host";
	import { windowFrame as frame } from "../../state/window-frame.svelte";
	import { buildMenus } from "../../menus";
	import { openLink } from "../../open-link";
	import { modalOpen } from "../../shortcuts";
	import { app } from "../../state/app.svelte";
	import { t } from "../../i18n/index.svelte";

	const appName = "LowMail";
	const detail = $derived(app.account?.email ?? "");

	const actions = {
		shortcuts: () => window.dispatchEvent(new CustomEvent("lm:shortcuts")),
		about: () => toast.info(`${appName} ${app.version} · AGPL-3.0-only · LowBloat`),
		quit: () => void exitApp(),
		docs: () => void openLink("https://github.com/LowBloat/LowMail#readme"),
	};

	const menus = $derived(buildMenus(actions));

	$effect(() => {
		if (IS_MAC) void setNativeAppMenu(menus, { label: t("menu.about"), action: actions.about }).catch(() => {});
	});

	let bar: HTMLElement | undefined = $state();
	let menuOpen = $state(false);
	// Alt pressed and released alone moves the focus to the menu bar, as on Windows.
	let altAlone = false;
	let focusBefore: HTMLElement | null = null;

	function focusMenuBar() {
		const active = document.activeElement;
		if (active instanceof HTMLElement && !bar?.contains(active)) focusBefore = active;
		bar?.querySelector<HTMLElement>("[role='menuitem']")?.focus();
	}

	function leaveMenuBar() {
		const target = focusBefore?.isConnected ? focusBefore : null;
		focusBefore = null;
		const item = document.activeElement;
		target?.focus();
		// Nothing had it before (the page's body cannot take it back).
		if (item instanceof HTMLElement && document.activeElement === item) item.blur();
	}

	function onWindowKeydown(event: KeyboardEvent) {
		altAlone = event.key === "Alt" && !event.repeat && !event.ctrlKey && !event.shiftKey && !event.metaKey;
		if (event.key !== "F10" || event.shiftKey || event.ctrlKey || event.altKey || IS_MAC || modalOpen()) return;
		event.preventDefault();
		focusMenuBar();
	}

	function onWindowKeyup(event: KeyboardEvent) {
		if (event.key !== "Alt" || !altAlone || IS_MAC || modalOpen()) return;
		altAlone = false;
		event.preventDefault();
		if (bar?.contains(document.activeElement)) leaveMenuBar();
		else focusMenuBar();
	}

	function onBarKeydown(event: KeyboardEvent) {
		if (event.key === "Escape" && !menuOpen) leaveMenuBar();
		// A menu whose items are all disabled leaves the focus on the bar, where
		// the arrows only move it: the open menu has to follow.
		const next = document.activeElement;
		if (menuOpen && (event.key === "ArrowLeft" || event.key === "ArrowRight") && next instanceof HTMLElement && next !== event.target && bar?.contains(event.target as Node)) {
			if (next.getAttribute("aria-expanded") === "false") next.click();
		}
	}

	onMount(() => {
		void frame.start();
		return () => frame.stop();
	});
</script>

<svelte:window onkeydowncapture={onWindowKeydown} onkeyup={onWindowKeyup} />

<TitleRow
	class={["lm-titlebar", !frame.focused && "lm-titlebar--inactive"].filter(Boolean).join(" ")}
	probe={{ os: windowOs }}
	maximized={frame.maximized}
	onminimize={frame.minimize}
	onmaximize={frame.toggleMaximize}
	onclose={frame.close}
>
	{#snippet leading()}
		{#if !IS_MAC}
			<img src="./favicon.svg" alt="" class="lm-titlebar__logo" draggable="false" />
			<!-- svelte-ignore a11y_no_static_element_interactions -->
			<div bind:this={bar} class="lm-titlebar__menus" onkeydown={onBarKeydown}>
				<Menubar class="lm-titlebar__bar" aria-label={t("menu.label")} onOpenChange={(open) => (menuOpen = open)}>
					{#each menus as menu (menu.id)}
						<MenubarMenu label={menu.label} class="lm-titlebar__item">
							{#each menu.entries as entry, i (i)}
								{#if isSeparator(entry)}
									<DropdownMenuSeparator />
								{:else if entry.checked !== undefined}
									<DropdownMenuCheckboxItem checked={entry.checked} disabled={entry.disabled} closeOnSelect onCheckedChange={() => void entry.action()}>
										{entry.label}
									</DropdownMenuCheckboxItem>
								{:else}
									<DropdownMenuItem disabled={entry.disabled} shortcut={entry.shortcut?.replace("Ctrl+", "Mod+")} onclick={() => void entry.action()}>
										{entry.label}
									</DropdownMenuItem>
								{/if}
							{/each}
						</MenubarMenu>
					{/each}
				</Menubar>
			</div>
		{/if}
	{/snippet}
	{#snippet title()}
		<!-- Centered on the window, not on the space between menus and buttons. -->
		<span class="lm-titlebar__title">
			<span class="lm-titlebar__name">{appName}</span>
			{#if detail}<span class="lm-titlebar__detail">— {detail}</span>{/if}
		</span>
	{/snippet}
</TitleRow>

<style>
	/* The row drags the window (Wails reads this property); its controls do not. */
	:global(.lm-titlebar) {
		--wails-draggable: drag;
		--ca-title-row: var(--lm-titlebar-h);
		--ca-window-pad: var(--ca-space-4);
		position: relative;
		flex-shrink: 0;
		gap: 0;
		border-bottom: 1px solid var(--ca-edge-separator);
		background: var(--ca-surface-sunken);
		box-shadow: none;
	}
	.lm-titlebar__menus,
	:global(.lm-titlebar button) {
		--wails-draggable: no-drag;
	}
	.lm-titlebar__logo {
		width: var(--lm-icon);
		height: var(--lm-icon);
		margin-right: var(--ca-space-2);
	}
	.lm-titlebar__menus :global(.lm-titlebar__bar) {
		gap: 0;
		padding: 0;
		border: 0;
		background: transparent;
	}
	.lm-titlebar__menus :global(.lm-titlebar__item) {
		block-size: var(--lm-control-sm);
		padding-inline: var(--ca-space-3-5);
		color: var(--ca-text-secondary);
		font-size: var(--ca-font-size-button);
		font-weight: inherit;
		cursor: default;
	}
	.lm-titlebar__menus :global(.lm-titlebar__item:is(:hover, :focus-visible, [data-state="open"])) {
		color: var(--ca-text-primary);
	}
	.lm-titlebar__title {
		position: absolute;
		inset: 0 auto 0 50%;
		transform: translateX(-50%);
		display: flex;
		align-items: center;
		gap: var(--ca-space-2);
		max-width: 45%;
		min-width: 0;
		font-size: var(--ca-font-size-button);
		pointer-events: none;
	}
	/* In a small window the middle is under the menus. */
	@media (max-width: 1199.98px) {
		.lm-titlebar__title {
			position: static;
			transform: none;
			justify-content: center;
			max-width: 100%;
		}
	}
	.lm-titlebar__name,
	.lm-titlebar__detail {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ca-text-secondary);
	}
	.lm-titlebar__name {
		font-weight: 600;
		color: var(--ca-text-primary);
	}
	:global(.lm-titlebar--inactive) .lm-titlebar__name {
		color: var(--ca-text-secondary);
	}
</style>
