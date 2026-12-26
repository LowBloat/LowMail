<script lang="ts">
	import { Button, Checkbox, DropdownMenu, DropdownMenuItem, DropdownMenuLabel, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuSeparator, EmptyState, IconButton, Spinner, Tooltip, formatNumber, toast } from "@codeatlasdev/ui";
	import { Archive, ArrowDownUp, Flag, Forward, Inbox, Mail, MailOpen, Menu, OctagonAlert, Paperclip, Reply, SearchX, Trash2, X, FolderInput, CircleAlert, AlarmClock, AlarmClockCheck, Tag, ChevronDown, ChevronRight, MessagesSquare, WifiOff } from "@lucide/svelte";
	import LabelChips from "./LabelChips.svelte";
	import SnoozeHint from "./SnoozeHint.svelte";
	import AccountChip from "./AccountChip.svelte";
	import { app } from "../../state/app.svelte";
	import { cache } from "../../state/cache.svelte";
	import { compose } from "../../state/compose.svelte";
	import { filterActive, keyOf, mail, parseKey, type RowKey } from "../../state/mail.svelte";
	import { searches } from "../../state/searches.svelte";
	import { saveMessage } from "../../message-files";
	import { i18n, t } from "../../i18n/index.svelte";
	import { displayName, folderLabel, listDate, size as fmtSize } from "../../format";
	import { toPanel, withPanel } from "../../search-query";
	import { peopleLabel, type ConversationRow } from "../../conversations";
	import type { MessageSummary, SortField } from "../../types";
	import SearchBox from "./SearchBox.svelte";

	let { narrow = false, compact = false, onfolders }: { narrow?: boolean; compact?: boolean; onfolders?: () => void } = $props();

	let scroller: HTMLDivElement | undefined = $state();
	let scrollTop = $state(0);
	let viewport = $state(400);
	let menu = $state<{ key: RowKey; x: number; y: number } | null>(null);

	/** The height of a row, read from an unseen one: it follows the density and the browser's text size. */
	let measured = $state(0);
	const rowHeight = $derived(measured || (compact ? 58 : 34));
	const first = $derived(Math.max(0, Math.floor(scrollTop / rowHeight) - 6));
	const last = $derived(Math.min(mail.keys.length, Math.ceil((scrollTop + viewport) / rowHeight) + 6));
	const slice = $derived(mail.keys.slice(first, last));
	const selecting = $derived(mail.selected.size > 0);
	const allSelected = $derived(mail.keys.length > 0 && mail.selected.size === mail.keys.length);
	const folder = $derived(mail.current);
	const sentLike = $derived(folder?.role === "sent" || folder?.role === "drafts");
	const searching = $derived(filterActive(mail.filter) || mail.searchEverywhere);
	const saved = $derived(searches.active);
	const title = $derived(
		mail.virtual === "unified" ? t("unified.inboxes") : mail.virtual === "flagged" ? t("unified.flagged") : saved ? saved.name : mail.searchEverywhere ? t("search.everywhere") : folder ? folderLabel(folder) : mail.folder,
	);
	// unified-followup: rows of the lists of every account name their account.
	const showFolder = $derived(mail.searchEverywhere || mail.virtual === "flagged");
	// The row of the open message: its own, or its collapsed conversation's.
	const openRow = $derived(mail.open ? mail.rowFor(mail.open) : null);
	const grouped = $derived(mail.conversations.size > 0);

	$effect(() => {
		void mail.ensureRows(first, last);
	});

	// Keep the keyboard cursor in view.
	$effect(() => {
		const key = mail.focused;
		if (!key || !scroller) return;
		const i = mail.keys.indexOf(key);
		if (i < 0) return;
		const top = i * rowHeight;
		if (top < scroller.scrollTop) scroller.scrollTop = top;
		else if (top + rowHeight > scroller.scrollTop + viewport) scroller.scrollTop = top + rowHeight - viewport;
	});

	// A new folder starts at the top.
	$effect(() => {
		void mail.folder;
		void mail.searchEverywhere;
		void mail.virtual;
		if (scroller) scroller.scrollTop = 0;
		scrollTop = 0;
	});

	// The quick filters are operators of the running search (is:unread...).
	const quickPanel = $derived(toPanel(mail.query));
	const quickFilter = $derived(quickPanel.unread ? "unread" : quickPanel.flagged ? "flagged" : quickPanel.unanswered ? "unanswered" : "all");

	function setQuickFilter(value: string) {
		const text = withPanel(mail.query, { unread: value === "unread", flagged: value === "flagged", unanswered: value === "unanswered" });
		const errors = mail.runQuery(text);
		if (errors.length) toast.error(errors.map((e) => e.term).join(", "));
	}

	function sender(m: MessageSummary) {
		if (sentLike) {
			const to = m.to.map((a) => displayName(a)).join(", ");
			return to ? `${t("list.to")} ${to}` : t("list.noRecipients");
		}
		return displayName(m.from[0]) || t("list.unknownSender");
	}

	/** A collapsed conversation names everyone in it ("Ana, me, Bruno"). */
	function people(m: MessageSummary | ConversationRow) {
		if (!("people" in m)) return sender(m);
		const names = peopleLabel(m.people, (e) => app.isMine(e), t("message.me"));
		if (sentLike) return names ? `${t("list.to")} ${names}` : t("list.noRecipients");
		return names || t("list.unknownSender");
	}

	function onRowClick(e: MouseEvent, key: RowKey) {
		mail.click(key, e);
	}

	let ranged = false;
	/** The row must not take the click too: it would open the message and select it alone. */
	function onTick(e: MouseEvent) {
		e.stopPropagation();
		ranged = e.shiftKey;
	}

	function onDragStart(e: DragEvent, key: RowKey) {
		if (!e.dataTransfer) return;
		const keys = mail.messagesOf(mail.selected.has(key) ? mail.keys.filter((k) => mail.selected.has(k)) : [key]);
		e.dataTransfer.setData("application/x-lowmail-keys", JSON.stringify(keys));
		e.dataTransfer.effectAllowed = "copyMove";
		const ghost = document.createElement("div");
		ghost.textContent = t("list.dragging", { n: keys.length });
		ghost.className = "lm-drag-ghost";
		document.body.appendChild(ghost);
		e.dataTransfer.setDragImage(ghost, -10, -10);
		setTimeout(() => ghost.remove(), 0);
	}

	function onContext(e: MouseEvent, key: RowKey) {
		e.preventDefault();
		if (!mail.selected.has(key)) {
			mail.selected.clear();
			mail.focused = key;
		}
		menu = { key, x: e.clientX, y: e.clientY };
	}

	const sortOptions: { value: SortField; label: string }[] = $derived([
		{ value: "date", label: t("sort.date") },
		{ value: "arrival", label: t("sort.arrival") },
		{ value: "from", label: t("sort.from") },
		{ value: "to", label: t("sort.to") },
		{ value: "subject", label: t("sort.subject") },
		{ value: "size", label: t("sort.size") },
	]);

	function folderName(path: string) {
		const f = mail.folders.find((x) => x.path === path);
		return f ? folderLabel(f) : path;
	}
</script>

<div class="lm-pane lm-list">
	<div class="lm-bar lm-list__bar">
		{#if narrow}
			<IconButton variant="ghost" size="sm" aria-label={t("folders.title")} onclick={onfolders}><Menu size={17} /></IconButton>
		{/if}
		{#if selecting}
			<Checkbox checked={allSelected} indeterminate={!allSelected} aria-label={t("list.selectAll")} onchange={(c) => (c ? mail.selectAll() : mail.selectNone())} />
			<span class="lm-bar__title">{t("list.selected", { n: mail.selected.size })}</span>
			<span class="lm-spacer"></span>
			<Tooltip content={t("action.toggleRead")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.toggleRead")} onclick={() => mail.toggleRead()}><MailOpen size={16} /></IconButton>{/snippet}</Tooltip>
			<Tooltip content={t("action.flag")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.flag")} onclick={() => mail.toggleFlag()}><Flag size={16} /></IconButton>{/snippet}</Tooltip>
			<Tooltip content={t("action.move")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.move")} onclick={() => window.dispatchEvent(new CustomEvent("lm:move"))}><FolderInput size={16} /></IconButton>{/snippet}</Tooltip>
			<Tooltip content={t("action.archive")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.archive")} onclick={() => mail.archive()}><Archive size={16} /></IconButton>{/snippet}</Tooltip>
			<Tooltip content={t("action.junk")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.junk")} onclick={() => mail.junk(folder?.role !== "junk")}><OctagonAlert size={16} /></IconButton>{/snippet}</Tooltip>
			<Tooltip content={t("action.delete")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.delete")} onclick={() => mail.remove()}><Trash2 size={16} /></IconButton>{/snippet}</Tooltip>
			<IconButton variant="ghost" size="sm" aria-label={t("list.clearSelection")} onclick={() => mail.selectNone()}><X size={16} /></IconButton>
		{:else}
			<span class="lm-bar__title" title={title}>{title}</span>
			{#if mail.total > 0}<span class="lm-hint lm-list__total">{formatNumber(mail.total, i18n.dateLocale)}</span>{/if}
			<span class="lm-spacer"></span>
			<!-- unified-followup: the merged lists are one row per message, newest first. -->
			{#if !mail.merged}
				<button
					type="button"
					class="lm-list__tool"
					class:lm-list__tool--on={app.settings.groupConversations}
					aria-pressed={app.settings.groupConversations}
					aria-label={t("conversations.group")}
					title={t("conversations.group")}
					onclick={() => mail.setGrouping(!app.settings.groupConversations)}><MessagesSquare size={15} /></button
				>
				<DropdownMenu align="end">
					{#snippet triggerChild(props)}
						<button {...props} type="button" class="lm-list__tool" aria-label={t("sort.label")} title={t("sort.label")}><ArrowDownUp size={15} /></button>
					{/snippet}
					<DropdownMenuRadioGroup value={mail.sort.field} onValueChange={(v: string) => mail.setSort({ field: v as SortField, descending: mail.sort.descending })}>
						{#each sortOptions as o (o.value)}
							<DropdownMenuRadioItem value={o.value}>{o.label}</DropdownMenuRadioItem>
						{/each}
					</DropdownMenuRadioGroup>
					<DropdownMenuSeparator />
					<DropdownMenuRadioGroup value={mail.sort.descending ? "desc" : "asc"} onValueChange={(v: string) => mail.setSort({ field: mail.sort.field, descending: v === "desc" })}>
						<DropdownMenuRadioItem value="desc">{t("sort.descending")}</DropdownMenuRadioItem>
						<DropdownMenuRadioItem value="asc">{t("sort.ascending")}</DropdownMenuRadioItem>
					</DropdownMenuRadioGroup>
					<DropdownMenuSeparator />
					<DropdownMenuLabel>{t("show.label")}</DropdownMenuLabel>
					<DropdownMenuRadioGroup value={quickFilter} onValueChange={(v: string) => setQuickFilter(v)}>
						<DropdownMenuRadioItem value="all">{t("show.all")}</DropdownMenuRadioItem>
						<DropdownMenuRadioItem value="unread">{t("show.unread")}</DropdownMenuRadioItem>
						<DropdownMenuRadioItem value="flagged">{t("show.flagged")}</DropdownMenuRadioItem>
						<DropdownMenuRadioItem value="unanswered">{t("show.unanswered")}</DropdownMenuRadioItem>
					</DropdownMenuRadioGroup>
				</DropdownMenu>
			{/if}
		{/if}
	</div>
	{#if mail.merged && mail.mergeSkipped.length}
		<p class="lm-hint lm-list__note" role="note">{t("unified.skipped", { accounts: mail.mergeSkipped.map((a) => app.accounts.find((x) => x.id === a)?.email ?? a).join(", ") })}</p>
	{/if}

	<div class="lm-list__search">
		<SearchBox />
	</div>

	{#if cache.offline}
		<div class="lm-list__offline" role="status"><WifiOff size={14} /><span>{t("cache.offlineBanner")}</span></div>
	{/if}

	<div class="lm-list__measure" class:lm-list__measure--compact={compact} bind:offsetHeight={measured} aria-hidden="true"></div>
	<div
		class="lm-list__scroll"
		data-ca-audit-ignore="text-spacing, text-zoom, truncated-with-room, mixed-language: a row shows the start of the sender and the subject; the message shows them whole"
		bind:this={scroller}
		bind:clientHeight={viewport}
		onscroll={() => (scrollTop = scroller?.scrollTop ?? 0)}
		role="listbox"
		aria-multiselectable="true"
		aria-label={title}
		tabindex="-1"
	>
		{#if mail.listError && !mail.keys.length}
			<EmptyState icon={CircleAlert} title={t("list.error")} description={mail.listError}>
				{#snippet actions()}<Button variant="outlined" size="sm" onclick={() => mail.loadList()}>{t("action.retry")}</Button>{/snippet}
			</EmptyState>
		{:else if mail.listLoading && !mail.keys.length}
			<div class="lm-list__loading"><Spinner size={22} label={t("app.loading")} /></div>
		{:else if !mail.keys.length}
			<EmptyState icon={searching ? SearchX : Inbox} title={searching ? t("list.noResults") : t("list.empty")} description={searching ? t("list.noResultsHint") : ""} />
		{:else}
			<div class="lm-list__space" style:height="{mail.keys.length * rowHeight}px">
				{#each slice as key, i (key)}
					{@const m = mail.summaryOf(key, sentLike)}
					{@const index = first + i}
					{@const count = mail.countOf(key)}
					{@const unfolded = mail.expanded.has(key)}
					<!-- Rows are driven by the list's keyboard shortcuts (J/K, arrows, Enter). -->
					<!-- svelte-ignore a11y_click_events_have_key_events -->
					<div
						class="lm-row"
						class:lm-row--compact={compact}
						class:lm-row--unread={m && !m.flags.seen}
						class:lm-row--selected={mail.selected.has(key)}
						class:lm-row--open={openRow === key}
						class:lm-row--focus={mail.focused === key}
						class:lm-row--inside={grouped && mail.isInside(key)}
						style:top="{index * rowHeight}px"
						style:height="{rowHeight}px"
						role="option"
						aria-selected={mail.selected.has(key) || openRow === key}
						tabindex="-1"
						draggable="true"
						onclick={(e) => onRowClick(e, key)}
						ondblclick={() => m && mail.folderByRole("drafts")?.path !== m.folder && mail.openRow(key)}
						oncontextmenu={(e) => onContext(e, key)}
						ondragstart={(e) => onDragStart(e, key)}
					>
						<span class="lm-row__check" class:lm-row__check--show={selecting}>
							<Checkbox checked={mail.selected.has(key)} aria-label={t("list.select")} onclick={onTick} onchange={() => mail.toggle(key, ranged)} />
						</span>
						{#if m}
							{#if compact}
								<div class="lm-row__body">
									<div class="lm-row__line">
										{#if grouped}{@render fold(key, count, unfolded)}{/if}
										{#if mail.merged}<AccountChip account={m.account} />{/if}
										<span class="lm-row__from lm-ellipsis">{people(m)}</span>
										{#if count > 1}<span class="lm-row__count" title={t("conversations.count", { n: count })}>{count}</span>{/if}
										{#if m.hasAttachments}<Paperclip size={13} class="lm-row__icon" />{/if}
										<span class="lm-row__date">{listDate(m.date)}</span>
									</div>
									<div class="lm-row__line">
										{#if m.flags.answered}<Reply size={13} class="lm-row__icon" />{:else if m.flags.forwarded}<Forward size={13} class="lm-row__icon" />{/if}
										{#if m.priority === "high"}<span class="lm-row__prio" title={t("message.highPriority")}>!</span>{/if}
										<span class="lm-row__subject lm-ellipsis">{m.subject || t("message.noSubject")}</span>
										<SnoozeHint message={m} />
										<LabelChips keywords={m.flags.keywords} max={2} account={m.account} />
										{#if showFolder}<span class="lm-row__folder">{folderName(m.folder)}</span>{/if}
										<button type="button" class="lm-row__flag" class:lm-row__flag--on={m.flags.flagged} aria-label={m.flags.flagged ? t("action.unflag") : t("action.flag")} onclick={(e) => (e.stopPropagation(), mail.setFlags(mail.messagesOf([key]), { flagged: !m.flags.flagged }))}>
											<Flag size={13} />
										</button>
									</div>
								</div>
							{:else}
								<button type="button" class="lm-row__flag" class:lm-row__flag--on={m.flags.flagged} aria-label={m.flags.flagged ? t("action.unflag") : t("action.flag")} onclick={(e) => (e.stopPropagation(), mail.setFlags(mail.messagesOf([key]), { flagged: !m.flags.flagged }))}>
									<Flag size={13} />
								</button>
								{#if grouped}{@render fold(key, count, unfolded)}{/if}
								{#if mail.merged}<AccountChip account={m.account} />{/if}
								<span class="lm-row__from lm-row__from--wide">
									<span class="lm-ellipsis">{people(m)}</span>
									{#if count > 1}<span class="lm-row__count" title={t("conversations.count", { n: count })}>{count}</span>{/if}
								</span>
								<span class="lm-row__status">
									{#if m.flags.answered}<Reply size={13} class="lm-row__icon" />{:else if m.flags.forwarded}<Forward size={13} class="lm-row__icon" />{/if}
									{#if m.priority === "high"}<span class="lm-row__prio" title={t("message.highPriority")}>!</span>{/if}
								</span>
								<span class="lm-row__subject lm-ellipsis">{m.subject || t("message.noSubject")}</span>
								<SnoozeHint message={m} />
								<LabelChips keywords={m.flags.keywords} max={3} account={m.account} />
								{#if showFolder}<span class="lm-row__folder">{folderName(m.folder)}</span>{/if}
								{#if m.hasAttachments}<Paperclip size={13} class="lm-row__icon" />{/if}
								<span class="lm-row__size lm-hint">{fmtSize(m.size)}</span>
								<span class="lm-row__date">{listDate(m.date)}</span>
							{/if}
						{:else}
							<div class="lm-row__body lm-row__placeholder" aria-hidden="true"><span></span><span></span></div>
						{/if}
					</div>
				{/each}
			</div>
		{/if}
	</div>
</div>

{#snippet fold(key: RowKey, count: number, unfolded: boolean)}
	{#if count > 1}
		<button
			type="button"
			class="lm-row__fold"
			aria-expanded={unfolded}
			aria-label={unfolded ? t("conversations.collapse") : t("conversations.expand")}
			onclick={(e) => (e.stopPropagation(), mail.expand(!unfolded, key))}
		>
			{#if unfolded}<ChevronDown size={14} />{:else}<ChevronRight size={14} />{/if}
		</button>
	{:else}
		<span class="lm-row__fold" aria-hidden="true"></span>
	{/if}
{/snippet}

{#if menu}
	{@const key = menu.key}
	{@const m = mail.summaryOf(key)}
	{@const ref = parseKey(key)}
	{@const many = mail.selected.size > 1}
	{@const whole = mail.countOf(key) > 1 && !mail.expanded.has(key)}
	<!-- "?.": a menu that closes reads where it was, to give the focus back. -->
	<DropdownMenu open anchor={{ x: menu?.x ?? 0, y: menu?.y ?? 0 }} onOpenChange={(o) => !o && (menu = null)}>
		{#if !many}
			<DropdownMenuItem onclick={() => mail.openRow(key)}>{t("action.open")}</DropdownMenuItem>
			<DropdownMenuSeparator />
			<DropdownMenuItem onclick={() => compose.open("reply", ref)}>{#snippet icon()}<Reply size={14} />{/snippet}{t("action.reply")}</DropdownMenuItem>
			<DropdownMenuItem onclick={() => compose.open("replyAll", ref)}>{t("action.replyAll")}</DropdownMenuItem>
			<DropdownMenuItem onclick={() => compose.open("forward", ref)}>{#snippet icon()}<Forward size={14} />{/snippet}{t("action.forward")}</DropdownMenuItem>
			<DropdownMenuSeparator />
		{/if}
		<DropdownMenuItem onclick={() => mail.toggleRead()}>{#snippet icon()}{#if m?.flags.seen}<Mail size={14} />{:else}<MailOpen size={14} />{/if}{/snippet}{m?.flags.seen && !many ? t("action.markUnread") : t("action.toggleRead")}</DropdownMenuItem>
		<DropdownMenuItem onclick={() => mail.toggleFlag()}>{#snippet icon()}<Flag size={14} />{/snippet}{m?.flags.flagged && !many ? t("action.unflag") : t("action.flag")}</DropdownMenuItem>
		<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:move"))}>{#snippet icon()}<FolderInput size={14} />{/snippet}{t("action.moveTo")}</DropdownMenuItem>
		<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:move", { detail: { copy: true } }))}>{t("action.copyTo")}</DropdownMenuItem>
		<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:labels"))}>{#snippet icon()}<Tag size={14} />{/snippet}{t("labels.apply")}</DropdownMenuItem>
		<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:remind"))}>{#snippet icon()}<AlarmClockCheck size={14} />{/snippet}{t("followup.remind")}</DropdownMenuItem>
		{#if folder?.role === "snoozed"}
			<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:snooze"))}>{#snippet icon()}<AlarmClock size={14} />{/snippet}{t("snooze.change")}</DropdownMenuItem>
			<DropdownMenuItem onclick={() => mail.unsnooze()}>{t("snooze.unsnooze")}</DropdownMenuItem>
		{:else}
			<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:snooze"))}>{#snippet icon()}<AlarmClock size={14} />{/snippet}{t("snooze.menu")}</DropdownMenuItem>
		{/if}
		<DropdownMenuItem onclick={() => mail.archive()}>{#snippet icon()}<Archive size={14} />{/snippet}{t("action.archive")}</DropdownMenuItem>
		{#if folder?.role === "junk"}
			<DropdownMenuItem onclick={() => mail.junk(false)}>{t("action.notJunk")}</DropdownMenuItem>
		{:else}
			<DropdownMenuItem onclick={() => mail.junk(true)}>{#snippet icon()}<OctagonAlert size={14} />{/snippet}{t("action.junk")}</DropdownMenuItem>
		{/if}
		{#if !many && !whole}
			<DropdownMenuItem onclick={() => saveMessage(ref.folder, ref.uid, ref.account)}>{t("action.downloadEml")}</DropdownMenuItem>
		{/if}
		<DropdownMenuSeparator />
		<DropdownMenuItem variant="destructive" onclick={() => mail.remove()}>{#snippet icon()}<Trash2 size={14} />{/snippet}{t("action.delete")}</DropdownMenuItem>
		<DropdownMenuItem variant="destructive" onclick={() => mail.remove(undefined, true)}>{t("action.deleteForever")}</DropdownMenuItem>
	</DropdownMenu>
{/if}

<style>
	.lm-list {
		flex: 1;
		min-height: 0;
		border-right: 1px solid var(--ca-edge-separator);
	}
	.lm-list__total {
		font-variant-numeric: tabular-nums;
	}
	.lm-list__tool {
		width: var(--lm-tool);
		height: var(--lm-tool);
		flex-shrink: 0;
		display: grid;
		place-items: center;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-list__tool:hover {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-list__tool--on {
		background: var(--lm-row-selected);
		color: var(--ca-text-primary);
	}
	.lm-list__note {
		margin: 0;
		padding: var(--ca-space-2) var(--ca-space-4);
		border-bottom: 1px solid var(--ca-edge-separator);
	}
	.lm-list__search {
		padding: var(--ca-space-2-5);
		border-bottom: 1px solid var(--ca-edge-separator);
	}
	.lm-list__offline {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2);
		padding: var(--ca-space-2) var(--ca-space-2-5);
		border-bottom: 1px solid var(--ca-edge-separator);
		background: var(--ca-surface-sunken);
		color: var(--ca-text-secondary);
		font-size: var(--ca-font-size-caption);
	}
	/* Touch makes the buttons larger: those of a selection take a second line on a phone. */
	@media (pointer: coarse) {
		.lm-list__bar {
			flex-wrap: wrap;
		}
	}
	.lm-list__measure {
		position: absolute;
		width: 1px;
		height: var(--lm-row-h-single);
		visibility: hidden;
	}
	.lm-list__measure--compact {
		height: var(--lm-row-h);
	}
	.lm-list__scroll {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		position: relative;
		outline-color: transparent;
	}
	.lm-list__loading {
		display: grid;
		place-items: center;
		padding: var(--ca-space-16) 0;
	}
	.lm-list__space {
		position: relative;
	}
	.lm-row {
		position: absolute;
		left: 0;
		right: 0;
		display: flex;
		align-items: center;
		gap: var(--ca-space-2-5);
		padding: 0 var(--ca-space-3-5) 0 var(--ca-space-1-5);
		border-bottom: 1px solid var(--ca-edge-separator);
		cursor: default;
		user-select: none;
		color: var(--ca-text-secondary);
		box-sizing: border-box;
	}
	.lm-row:hover {
		background: var(--lm-row-hover);
	}
	.lm-row--unread {
		color: var(--ca-text-primary);
		font-weight: 650;
	}
	.lm-row--unread::before {
		content: "";
		position: absolute;
		left: 0;
		top: 0;
		bottom: 0;
		width: var(--lm-accent);
		background: var(--lm-signal);
	}
	.lm-row--selected {
		background: var(--lm-row-selected);
	}
	.lm-row--open {
		background: var(--lm-row-open);
		color: var(--ca-text-primary);
	}
	.lm-row--focus {
		outline: 1px solid var(--ca-edge-boundary);
		outline-offset: -1px;
	}
	.lm-row__check {
		width: var(--lm-check-w);
		flex-shrink: 0;
		display: grid;
		place-items: center;
		opacity: 0;
	}
	.lm-row:hover .lm-row__check,
	.lm-row__check:focus-within,
	.lm-row__check--show,
	.lm-row--selected .lm-row__check {
		opacity: 1;
	}
	.lm-row__body {
		flex: 1;
		min-width: 0;
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-0-5);
	}
	.lm-row__line {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2);
		min-width: 0;
	}
	.lm-row__from {
		flex: 1;
		color: inherit;
	}
	.lm-row__from--wide {
		flex: 0 0 26%;
		max-width: var(--lm-from-w);
		display: flex;
		align-items: center;
		gap: var(--ca-space-1-5);
		min-width: 0;
	}
	/* conversations: the fold toggle, the message count and the messages under an expanded row */
	.lm-row__fold {
		width: var(--lm-icon);
		height: var(--lm-icon);
		flex-shrink: 0;
		display: grid;
		place-items: center;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	button.lm-row__fold:hover {
		color: var(--ca-text-primary);
		background: var(--lm-row-hover);
	}
	.lm-row__count {
		flex-shrink: 0;
		font-size: var(--ca-font-size-caption);
		font-variant-numeric: tabular-nums;
		color: var(--ca-text-secondary);
		font-weight: 500;
	}
	/* Compact rows: the count follows the names, not the date ("4 seg." read as seconds). */
	.lm-row__line .lm-row__from:has(+ .lm-row__count) {
		flex: 0 1 auto;
	}
	.lm-row__line .lm-row__count {
		margin-right: auto;
	}
	.lm-row--inside .lm-row__from {
		padding-left: var(--ca-space-4);
	}
	.lm-row__subject {
		flex: 1;
	}
	.lm-row--compact .lm-row__subject {
		font-weight: inherit;
		color: inherit;
		font-size: var(--ca-font-size-button);
	}
	.lm-row__status {
		display: flex;
		align-items: center;
		gap: var(--ca-space-0-5);
		width: var(--lm-tool-sm);
		flex-shrink: 0;
	}
	.lm-row__date {
		flex-shrink: 0;
		font-size: var(--ca-font-size-body2);
		font-variant-numeric: tabular-nums;
		color: var(--ca-text-secondary);
		font-weight: 500;
	}
	.lm-row--unread .lm-row__date {
		color: var(--ca-text-primary);
		font-weight: 650;
	}
	.lm-row__size {
		width: var(--lm-size-w);
		text-align: right;
		flex-shrink: 0;
		font-weight: 400;
	}
	.lm-row__folder {
		flex-shrink: 0;
		font-size: var(--ca-font-size-caption);
		font-weight: 500;
		padding: 0 var(--ca-space-1-5);
		border: 1px solid var(--lm-edge-frame);
		color: var(--ca-text-secondary);
		max-width: var(--lm-folder-tag-w);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.lm-row__prio {
		color: var(--lm-danger);
		font-weight: 800;
	}
	:global(.lm-row__icon) {
		flex-shrink: 0;
		color: var(--ca-text-secondary);
	}
	.lm-row__flag {
		width: var(--lm-tool-sm);
		height: var(--lm-tool-sm);
		flex-shrink: 0;
		display: grid;
		place-items: center;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
		opacity: 0;
	}
	.lm-row:hover .lm-row__flag,
	.lm-row__flag:focus-visible,
	.lm-row__flag--on {
		opacity: 1;
	}
	.lm-row__flag--on {
		color: var(--lm-flag);
	}
	.lm-row__flag--on :global(svg) {
		fill: currentColor;
	}
	.lm-row__placeholder span {
		display: block;
		height: var(--ca-space-3);
		background: var(--ca-surface-sunken);
	}
	.lm-row__placeholder span:first-child {
		width: 40%;
	}
	.lm-row__placeholder span:last-child {
		width: 75%;
	}
	:global(.lm-drag-ghost) {
		position: fixed;
		top: -100px;
		padding: var(--ca-space-2) var(--ca-space-3-5);
		background: var(--ca-brand-fill);
		color: var(--ca-brand-contrast);
		font-weight: 650;
		font-size: var(--ca-font-size-button);
	}
</style>
