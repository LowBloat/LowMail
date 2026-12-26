<script lang="ts">
	import { MediaQuery } from "svelte/reactivity";
	import { Avatar, Badge, Button, Dialog, DropdownMenu, DropdownMenuItem, DropdownMenuSeparator, EmptyState, IconButton, Lightbox, Skeleton, Tooltip, colorScheme, copyToClipboard, formatDate, toast } from "@codeatlasdev/ui";
	import {
		Archive,
		ArrowLeft,
		BellOff,
		CircleAlert,
		Download,
		Ellipsis,
		ExternalLink,
		File,
		FileArchive,
		FileImage,
		FileSpreadsheet,
		FileText,
		Flag,
		Forward,
		Image,
		Mail,
		MailCheck,
		MailOpen,
		MessagesSquare,
		OctagonAlert,
		Reply,
		ReplyAll,
		Trash2,
		EyeOff,
		Link2Off,
		ShieldAlert,
		Undo2,
		AlarmClock,
		AlarmClockCheck,
		AlarmClockOff,
		Tag,
		Sparkles,
		KeyRound,
	} from "@lucide/svelte";
	import { isDesktop } from "../../api";
	import { openAttachment, saveAttachment, saveMessage } from "../../message-files";
	import { app } from "../../state/app.svelte";
	import { compose } from "../../state/compose.svelte";
	import { callFor, keyOfMessage, mail } from "../../state/mail.svelte";
	import { unified } from "../../state/unified.svelte";
	import { errorText, i18n, t } from "../../i18n/index.svelte";
	import { displayName, formatAddress, fullDate, initials, listDate, size } from "../../format";
	import type { Address, AttachmentInfo, MessageSummary, TrustWarning } from "../../types";
	import MessageFrame from "./MessageFrame.svelte";
	import UnsubscribeDialog from "./UnsubscribeDialog.svelte";
	import TrustBadge from "./TrustBadge.svelte";
	import InviteCard from "./InviteCard.svelte";
	import PgpBadge from "./PgpBadge.svelte";
	import PgpNotice from "./PgpNotice.svelte";
	import { isKeyFile, pgp } from "../../state/pgp.svelte";
	import { printMessage } from "../../print";
	import { quoteValue } from "../../search-query";
	import { labels } from "../../state/labels.svelte";
	import LabelChips from "./LabelChips.svelte";
	import SnoozeHint from "./SnoozeHint.svelte";
	import { joinConversation } from "../../conversations";
	import { ai } from "../../state/ai.svelte";
	import AiSummary from "./AiSummary.svelte";
	import { draftReplyTo } from "../../ai-commands";

	let { back = false }: { back?: boolean } = $props();

	/** Touch makes the buttons of the bar larger: where they no longer fit, some move to its menu. */
	const touch = new MediaQuery("pointer: coarse");
	let width = $state(0);
	// With a mouse too, where the "more" menu would not fit.
	const tight = $derived(width < (touch.current ? 640 : ai.enabled ? 330 : 290));

	let details = $state(false);
	let showHeaders = $state(false);
	let receiptDismissed = $state(false);

	const m = $derived(mail.message);
	// A message of the lists of every account carries its account: replies,
	// files and actions go there (unified-followup).
	const ref = $derived(m ? { folder: m.folder, uid: m.uid, account: m.account } : null);
	const accountChip = $derived(mail.merged && m?.account ? unified.chip(m.account) : null);
	const files = $derived(m?.attachments.filter((a) => !a.inline) ?? []);
	const inFolder = $derived(m ? mail.folders.find((f) => f.path === m.folder) : undefined);
	const totalFiles = $derived(files.reduce((s, a) => s + a.size, 0));
	const wantsReceipt = $derived(
		!!m?.receiptTo && !receiptDismissed && app.settings.readReceipts === "ask" && !m.flags.keywords?.some((k) => k.toLowerCase() === "$mdnsent") && inFolder?.role !== "sent",
	);
	const unsubscribe = $derived(m?.unsubscribeInfo ?? null);
	let unsubscribeOpen = $state(false);
	let summary = $state<ReturnType<typeof AiSummary> | null>(null);
	/** The list row of the open message: its snooze mark (labels-snooze-schedule). */
	const openRow = $derived(m ? mail.rows.get(keyOfMessage(m)) : undefined);

	$effect(() => {
		void mail.open;
		details = false;
		showHeaders = false;
		receiptDismissed = false;
		unsubscribeOpen = false;
	});

	// The conversation of the open message, loaded after the message itself,
	// with the messages the grouped list put in its conversation. Shown open
	// when the list is grouped by conversation.
	let found = $state<MessageSummary[]>([]);
	const thread = $derived(joinConversation(found, m ? mail.conversationOf(keyOfMessage(m)) : []));
	let threadOpen = $state(false);
	let threadKey = "";
	$effect(() => {
		const msg = m;
		const key = msg ? keyOfMessage(msg) : "";
		if (!msg || key === threadKey) return;
		// Still in the conversation shown for the previous message (`thread`
		// already holds the new message's list conversation).
		const keepOpen = found.some((t) => keyOfMessage(t) === key) || (!!threadKey && mail.conversationOf(threadKey).some((t) => keyOfMessage(t) === key));
		threadKey = key;
		if (!keepOpen) {
			found = [];
			threadOpen = mail.conversations.size > 0;
		}
		void callFor<MessageSummary[]>(msg.account, "messages.thread", { folder: msg.folder, uid: msg.uid })
			.then((list) => {
				if (threadKey === key) found = msg.account ? list.map((s) => ({ ...s, account: msg.account })) : list;
			})
			.catch(() => {});
	});

	// Previews of image attachments, loaded on demand.
	const images = $derived(files.filter((a) => a.contentType.startsWith("image/") && a.contentType !== "image/svg+xml" && a.size <= 8 * 1024 * 1024));
	let previews = $state<Record<string, string>>({});
	let lightbox = $state(-1);
	$effect(() => {
		const msg = m;
		previews = {};
		if (!msg) return;
		for (const a of images) {
			void callFor<{ url: string }>(msg.account, "messages.attachmentData", { folder: msg.folder, uid: msg.uid, part: a.part })
				.then((r) => {
					if (mail.message === msg) previews = { ...previews, [a.part]: r.url };
				})
				.catch(() => {});
		}
	});
	const lightboxItems = $derived(images.filter((a) => previews[a.part]).map((a) => ({ src: previews[a.part], alt: a.filename, caption: a.filename })));

	function openFromThread(s: MessageSummary) {
		void mail.openMessage(keyOfMessage(s));
	}

	function fileIcon(a: AttachmentInfo) {
		const ct = a.contentType;
		if (ct.startsWith("image/")) return FileImage;
		if (ct === "application/pdf" || ct.startsWith("text/") || ct.includes("word") || ct.includes("opendocument.text")) return FileText;
		if (ct.includes("zip") || ct.includes("compressed") || ct.includes("tar") || ct.includes("rar")) return FileArchive;
		if (ct.includes("sheet") || ct.includes("excel") || ct === "text/csv") return FileSpreadsheet;
		if (ct === "message/rfc822") return Mail;
		return File;
	}

	function people(list: Address[]) {
		return list.map((a) => (app.isMine(a.email) ? t("message.me") : displayName(a))).join(", ");
	}

	function writeTo(a: Address) {
		void compose.open("new", null, { to: [a] });
	}

	async function addContact(a: Address) {
		try {
			await callFor(m?.account, "contacts.save", { contact: { name: a.name ?? "", emails: [a.email] } });
			toast.success(t("contacts.added", { name: displayName(a) }));
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	function searchFrom(a: Address) {
		mail.runQuery(`from:${quoteValue(a.email)} in:all`);
	}

	function warningText(w: TrustWarning): string {
		switch (w.kind) {
			case "notAuthenticated":
				return t("trust.warn.notAuthenticated");
			case "displayNameAddress":
				return t("trust.warn.displayName", { shown: w.shown, actual: w.actual });
			case "lookalike":
				return t("trust.warn.lookalike", { domain: w.domain, imitates: w.imitates });
		}
	}

	function shortDate(ms: number) {
		return formatDate(ms, i18n.dateLocale, { day: "numeric", month: "long", year: "numeric" });
	}
</script>

{#snippet addressMenu(a: Address)}
	<DropdownMenu>
		{#snippet triggerChild(props)}
			<button {...props} type="button" class="lm-addr" title={a.email}>{displayName(a)}</button>
		{/snippet}
		<DropdownMenuItem onclick={() => writeTo(a)}>{t("message.writeTo")}</DropdownMenuItem>
		<DropdownMenuItem onclick={() => addContact(a)}>{t("message.addContact")}</DropdownMenuItem>
		<DropdownMenuItem onclick={() => searchFrom(a)}>{t("message.searchFrom")}</DropdownMenuItem>
		<DropdownMenuItem onclick={() => copyToClipboard(a.email).then((ok) => ok && toast.success(t("message.copied")))}>{t("message.copyAddress")}</DropdownMenuItem>
	</DropdownMenu>
{/snippet}

{#snippet backButton()}
	<IconButton variant="ghost" size="sm" aria-label={t("action.back")} onclick={() => mail.closeMessage()}><ArrowLeft size={17} /></IconButton>
{/snippet}

<div class="lm-pane lm-reader" bind:clientWidth={width}>
	<!-- Over the list (phones), a message that did not load must have a way out too. -->
	{#if back && mail.open && !m}<div class="lm-bar">{@render backButton()}</div>{/if}
	{#if !mail.open}
		<div class="lm-reader__empty">
			<EmptyState icon={Mail} title={mail.selected.size ? t("reader.selected", { n: mail.selected.size }) : t("reader.none")} description={mail.selected.size ? "" : t("reader.noneHint")} />
		</div>
	{:else if mail.messageError && !m}
		<div class="lm-reader__empty">
			<EmptyState icon={CircleAlert} title={t("reader.error")} description={mail.messageError}>
				{#snippet actions()}<Button variant="outlined" size="sm" onclick={() => mail.open && mail.openMessage(mail.open)}>{t("action.retry")}</Button>{/snippet}
			</EmptyState>
		</div>
	{:else if !m}
		<div class="lm-reader__loading" aria-busy="true">
			<Skeleton variant="text" width="60%" height={24} />
			<Skeleton variant="text" rows={2} />
			<Skeleton variant="rectangular" height={220} />
		</div>
	{:else}
		<div class="lm-bar lm-reader__bar">
			{#if back}{@render backButton()}{/if}
			<Button variant="ghost" size="sm" aria-label={t("action.reply")} onclick={() => ref && compose.open("reply", ref)}>
				{#snippet leading()}<Reply size={15} />{/snippet}
				<span class="lm-hide-phone">{t("action.reply")}</span>
			</Button>
			<Button variant="ghost" size="sm" aria-label={t("action.replyAll")} onclick={() => ref && compose.open("replyAll", ref)}>
				{#snippet leading()}<ReplyAll size={15} />{/snippet}
				<span class="lm-hide-narrow">{t("action.replyAll")}</span>
			</Button>
			{#if !tight}
				<DropdownMenu>
					{#snippet triggerChild(props)}
						<button {...props} type="button" class="lm-ghost-btn" aria-label={t("action.forward")}>
							<Forward size={15} />
							<span class="lm-hide-narrow">{t("action.forward")}</span>
						</button>
					{/snippet}
					<DropdownMenuItem onclick={() => ref && compose.open("forward", ref)}>{t("action.forwardInline")}</DropdownMenuItem>
					<DropdownMenuItem onclick={() => ref && compose.open("forwardAttachment", ref)}>{t("action.forwardAttachment")}</DropdownMenuItem>
				</DropdownMenu>
			{/if}
			<span class="lm-spacer"></span>
			{#if ai.enabled}
				<DropdownMenu align="end">
					{#snippet triggerChild(props)}
						<button {...props} type="button" class="lm-reader__more" aria-label={t("ai.menu")} title={t("ai.menu")}><Sparkles size={16} /></button>
					{/snippet}
					<DropdownMenuItem onclick={() => summary?.start(false)}>{t("ai.summarize")}</DropdownMenuItem>
					{#if thread.length > 1}
						<DropdownMenuItem onclick={() => summary?.start(true)}>{t("ai.summarizeThread")}</DropdownMenuItem>
					{/if}
					<DropdownMenuItem onclick={() => ref && draftReplyTo(ref)}>{t("ai.draftReply")}</DropdownMenuItem>
				</DropdownMenu>
			{/if}
			{#if !tight}
				<Tooltip content={`${t("labels.apply")} (L)`}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("labels.apply")} onclick={() => window.dispatchEvent(new CustomEvent("lm:labels"))}><Tag size={16} /></IconButton>{/snippet}</Tooltip>
				{#if inFolder?.role === "snoozed"}
					<Tooltip content={t("snooze.unsnooze")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("snooze.unsnooze")} onclick={() => mail.unsnooze()}><AlarmClockOff size={16} /></IconButton>{/snippet}</Tooltip>
				{:else}
					<Tooltip content={`${t("snooze.menu")} (B)`}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("snooze.menu")} onclick={() => window.dispatchEvent(new CustomEvent("lm:snooze"))}><AlarmClock size={16} /></IconButton>{/snippet}</Tooltip>
				{/if}
			{/if}
			<Tooltip content={`${t("action.archive")} (E)`}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.archive")} onclick={() => mail.archive()}><Archive size={16} /></IconButton>{/snippet}</Tooltip>
			{#if !tight}
				{#if inFolder?.role === "junk"}
					<Tooltip content={t("action.notJunk")}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.notJunk")} onclick={() => mail.junk(false)}><MailCheck size={16} /></IconButton>{/snippet}</Tooltip>
				{:else}
					<Tooltip content={`${t("action.junk")} (!)`}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.junk")} onclick={() => mail.junk(true)}><OctagonAlert size={16} /></IconButton>{/snippet}</Tooltip>
				{/if}
			{/if}
			<Tooltip content={`${t("action.delete")} (Del)`}>{#snippet triggerChild(props)}<IconButton {...props} variant="ghost" size="sm" aria-label={t("action.delete")} onclick={() => mail.remove()}><Trash2 size={16} /></IconButton>{/snippet}</Tooltip>
			<DropdownMenu align="end">
				{#snippet triggerChild(props)}
					<button {...props} type="button" class="lm-reader__more" aria-label={t("action.more")} title={t("action.more")}><Ellipsis size={17} /></button>
				{/snippet}
				{#if tight}
					<DropdownMenuItem onclick={() => ref && compose.open("forward", ref)}>{t("action.forwardInline")}</DropdownMenuItem>
					<DropdownMenuItem onclick={() => ref && compose.open("forwardAttachment", ref)}>{t("action.forwardAttachment")}</DropdownMenuItem>
					<DropdownMenuSeparator />
					<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:labels"))}>
						{#snippet icon()}<Tag size={14} />{/snippet}
						{t("labels.apply")}
					</DropdownMenuItem>
					{#if inFolder?.role === "snoozed"}
						<DropdownMenuItem onclick={() => mail.unsnooze()}>
							{#snippet icon()}<AlarmClockOff size={14} />{/snippet}
							{t("snooze.unsnooze")}
						</DropdownMenuItem>
					{:else}
						<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:snooze"))}>
							{#snippet icon()}<AlarmClock size={14} />{/snippet}
							{t("snooze.menu")}
						</DropdownMenuItem>
					{/if}
					{#if inFolder?.role === "junk"}
						<DropdownMenuItem onclick={() => mail.junk(false)}>
							{#snippet icon()}<MailCheck size={14} />{/snippet}
							{t("action.notJunk")}
						</DropdownMenuItem>
					{:else}
						<DropdownMenuItem onclick={() => mail.junk(true)}>
							{#snippet icon()}<OctagonAlert size={14} />{/snippet}
							{t("action.junk")}
						</DropdownMenuItem>
					{/if}
				{/if}
				<DropdownMenuItem onclick={() => mail.setFlags([keyOfMessage(m)], { seen: !m.flags.seen })}>
					{#snippet icon()}{#if m.flags.seen}<Mail size={14} />{:else}<MailOpen size={14} />{/if}{/snippet}
					{m.flags.seen ? t("action.markUnread") : t("action.markRead")}
				</DropdownMenuItem>
				<DropdownMenuItem onclick={() => mail.setFlags([keyOfMessage(m)], { flagged: !m.flags.flagged })}>
					{#snippet icon()}<Flag size={14} />{/snippet}
					{m.flags.flagged ? t("action.unflag") : t("action.flag")}
				</DropdownMenuItem>
				<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:move"))}>{t("action.moveTo")}</DropdownMenuItem>
				<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:move", { detail: { copy: true } }))}>{t("action.copyTo")}</DropdownMenuItem>
				<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:remind"))}>
					{#snippet icon()}<AlarmClockCheck size={14} />{/snippet}
					{t("followup.remind")}
				</DropdownMenuItem>
				<DropdownMenuSeparator />
				<DropdownMenuItem onclick={() => ref && compose.open("editAsNew", ref)}>{t("action.editAsNew")}</DropdownMenuItem>
				<DropdownMenuItem onclick={() => printMessage(m)}>{t("action.print")}</DropdownMenuItem>
				<DropdownMenuItem onclick={() => ref && saveMessage(ref.folder, ref.uid, ref.account)}>{t("action.downloadEml")}</DropdownMenuItem>
				<DropdownMenuItem onclick={() => (showHeaders = !showHeaders)}>{showHeaders ? t("action.hideHeaders") : t("action.showHeaders")}</DropdownMenuItem>
				<DropdownMenuItem onclick={() => mail.viewSource()}>{t("action.viewSource")}</DropdownMenuItem>
				<DropdownMenuSeparator />
				<DropdownMenuItem variant="destructive" onclick={() => mail.remove(undefined, true)}>{t("action.deleteForever")}</DropdownMenuItem>
			</DropdownMenu>
		</div>

		<div class="lm-scroll lm-reader__scroll">
			<header class="lm-reader__head">
				<div class="lm-reader__subject">
					<h1>{m.subject || t("message.noSubject")}</h1>
					<button type="button" class="lm-reader__flag" class:lm-reader__flag--on={m.flags.flagged} aria-label={m.flags.flagged ? t("action.unflag") : t("action.flag")} onclick={() => mail.setFlags([keyOfMessage(m)], { flagged: !m.flags.flagged })}>
						<Flag size={17} />
					</button>
				</div>
				{#if labels.of(m.flags.keywords).length || openRow?.snooze}
					<div class="lm-reader__marks">
						<LabelChips keywords={m.flags.keywords} />
						{#if openRow}<SnoozeHint message={openRow} long />{/if}
					</div>
				{/if}
				<div class="lm-reader__sender">
					<Avatar size="md" fallback={initials(m.from[0])} alt="" decorative />
					<div class="lm-reader__who">
						<div class="lm-reader__from" data-ca-audit-ignore="text-zoom, text-spacing: the details show the whole address">
							{#each m.from as a (a.email)}
								{@render addressMenu(a)}
								<span class="lm-hint lm-ellipsis">&lt;{a.email}&gt;</span>
							{/each}
							{#if m.trust.auth}<TrustBadge auth={m.trust.auth} />{/if}
							{#if m.pgp}<PgpBadge info={m.pgp} />{/if}
						</div>
						<button type="button" class="lm-reader__to lm-ellipsis" onclick={() => (details = !details)} aria-expanded={details}>
							{t("message.toLine", { to: people([...m.to, ...m.cc]) || t("list.noRecipients") })} ▾
						</button>
					</div>
					{#if accountChip}<span class="lm-label" data-color={accountChip.color} title={accountChip.title} data-testid="reader-account">{accountChip.text}</span>{/if}
					<span class="lm-reader__date" title={fullDate(m.date)}>{listDate(m.date)}</span>
				</div>
				{#if details}
					<dl class="lm-reader__details">
						<dt>{t("message.from")}</dt>
						<dd>{m.from.map(formatAddress).join(", ")}</dd>
						{#if m.replyTo.length}<dt>{t("message.replyTo")}</dt><dd>{m.replyTo.map(formatAddress).join(", ")}</dd>{/if}
						<dt>{t("message.to")}</dt>
						<dd>{#each m.to as a, i (a.email)}{#if i > 0}, {/if}{@render addressMenu(a)}{/each}</dd>
						{#if m.cc.length}<dt>{t("message.cc")}</dt><dd>{#each m.cc as a, i (a.email)}{#if i > 0}, {/if}{@render addressMenu(a)}{/each}</dd>{/if}
						{#if m.bcc.length}<dt>{t("message.bcc")}</dt><dd>{m.bcc.map(formatAddress).join(", ")}</dd>{/if}
						<dt>{t("message.date")}</dt>
						<dd>{fullDate(m.date)}</dd>
						<dt>{t("message.size")}</dt>
						<dd>{size(m.size)}</dd>
						{#if m.priority !== "normal"}<dt>{t("message.priority")}</dt><dd>{t(`priority.${m.priority}`)}</dd>{/if}
					</dl>
				{/if}
			</header>

			{#each m.trust.warnings as w, i (i)}
				<div class="lm-banner lm-banner--danger" role="alert">
					<ShieldAlert size={16} aria-hidden="true" />
					<span>{warningText(w)}</span>
				</div>
			{/each}
			{#if m.trust.linkMismatches}
				<div class="lm-banner lm-banner--warn" role="note">
					<Link2Off size={16} aria-hidden="true" />
					<span>{t("trust.links", { n: m.trust.linkMismatches })}</span>
				</div>
			{/if}
			{#if m.trust.replyToDomain}
				<div class="lm-banner lm-banner--quiet" role="note">
					<Undo2 size={16} aria-hidden="true" />
					<span>{t("trust.replyTo", { domain: m.trust.replyToDomain })}</span>
				</div>
			{/if}
			{#if m.trust.trackers && !(m.remoteContent && !mail.allowRemote)}
				<div class="lm-banner lm-banner--quiet" role="note">
					<EyeOff size={16} aria-hidden="true" />
					<span>{t("trust.trackersAlways", { n: m.trust.trackers })}</span>
				</div>
			{/if}
			{#if m.remoteContent && !mail.allowRemote}
				<div class="lm-banner">
					<Image size={16} />
					<span>{t("message.remoteBlocked")}</span>
					{#if m.trust.trackers}
						<Badge tone="neutral" subtle size="sm">{t("trust.trackers", { n: m.trust.trackers })}</Badge>
					{/if}
					<span class="lm-spacer"></span>
					<Button variant="outlined" size="sm" onclick={() => mail.showImages()}>{t("message.showImages")}</Button>
					{#if m.from[0]}
						<Button variant="ghost" size="sm" onclick={() => mail.showImages(true)}>{t("message.alwaysFrom", { sender: m.from[0].email })}</Button>
					{/if}
				</div>
			{/if}
			{#if wantsReceipt}
				<div class="lm-banner">
					<MailCheck size={16} />
					<span>{t("message.receiptAsked", { who: displayName(m.receiptTo) })}</span>
					<span class="lm-spacer"></span>
					<Button variant="outlined" size="sm" onclick={() => mail.sendReceipt()}>{t("message.sendReceipt")}</Button>
					<Button variant="ghost" size="sm" onclick={() => (receiptDismissed = true)}>{t("message.ignore")}</Button>
				</div>
			{/if}
			{#if unsubscribe}
				<div class="lm-banner lm-banner--quiet">
					{#if unsubscribe.unsubscribedAt}
						<BellOff size={16} aria-hidden="true" />
						<span>{t("unsubscribe.unsubscribed", { date: shortDate(unsubscribe.unsubscribedAt) })}</span>
						<span class="lm-spacer"></span>
						<Button variant="ghost" size="sm" onclick={() => (unsubscribeOpen = true)}>{t("unsubscribe.again")}</Button>
					{:else}
						<span>{t("message.listMail")}</span>
						<span class="lm-spacer"></span>
						<Button variant="ghost" size="sm" onclick={() => (unsubscribeOpen = true)}>{t("message.unsubscribe")}</Button>
					{/if}
				</div>
			{/if}
			{#if m.pgp}<PgpNotice message={m} />{/if}
			{#each m.invites ?? [] as inv, i (`${m.folder}:${m.uid}:${i}`)}
				<InviteCard message={m} invite={inv} />
			{/each}

			{#if showHeaders}
				<table class="lm-headers">
					<tbody>
						{#each m.headers as [name, value], i (i)}
							<tr><th>{name}</th><td>{value}</td></tr>
						{/each}
					</tbody>
				</table>
			{/if}

			<AiSummary bind:this={summary} target={ref} />

			{#if thread.length > 1}
				<section class="lm-thread" aria-label={t("thread.title")}>
					<button type="button" class="lm-thread__toggle" aria-expanded={threadOpen} onclick={() => (threadOpen = !threadOpen)}>
						<MessagesSquare size={15} />
						{t("thread.count", { n: thread.length })}
						<span class="lm-hint">{threadOpen ? "▴" : "▾"}</span>
					</button>
					{#if threadOpen}
						<ol class="lm-thread__list">
							{#each thread as s (keyOfMessage(s))}
								{@const current = s.folder === m.folder && s.uid === m.uid}
								<li>
									<button type="button" class="lm-thread__item" class:lm-thread__item--current={current} class:lm-thread__item--unread={!s.flags.seen} aria-current={current ? "true" : undefined} onclick={() => openFromThread(s)}>
										<span class="lm-thread__who lm-ellipsis">{app.isMine(s.from[0]?.email ?? "") ? t("message.me") : displayName(s.from[0])}</span>
										<span class="lm-thread__subject lm-ellipsis">{s.subject || t("message.noSubject")}</span>
										<span class="lm-hint lm-thread__date">{listDate(s.date)}</span>
									</button>
								</li>
							{/each}
						</ol>
					{/if}
				</section>
			{/if}

			{#if m.html}
				{#key `${m.folder}:${m.uid}:${mail.allowRemote}`}
					<MessageFrame html={m.html} remote={mail.allowRemote} title={m.subject || t("message.noSubject")} dark={colorScheme.isDark} />
				{/key}
			{:else if !(m.pgp?.encrypted && m.pgp.decryption !== "decrypted")}
				<p class="lm-hint lm-reader__nobody">{t("message.noBody")}</p>
			{/if}

			{#if files.length}
				<section class="lm-files" aria-label={t("message.attachments")}>
					<div class="lm-files__head">
						<span>{t("message.attachmentsCount", { n: files.length })} · {size(totalFiles)}</span>
					</div>
					{#if images.length}
						<div class="lm-thumbs">
							{#each images as a (a.part)}
								{#if previews[a.part]}
									<button type="button" class="lm-thumb" title={a.filename} onclick={() => (lightbox = lightboxItems.findIndex((i) => i.alt === a.filename))}>
										<img src={previews[a.part]} alt={a.filename} loading="lazy" />
									</button>
								{/if}
							{/each}
						</div>
					{/if}
					<ul class="lm-files__list">
						{#each files as a (a.part)}
							{@const Icon = fileIcon(a)}
							<li class="lm-file">
								<Icon size={22} />
								<div class="lm-file__info">
									<span class="lm-file__name lm-ellipsis" title={a.filename}>{a.filename}</span>
									<span class="lm-hint">{size(a.size)}</span>
								</div>
								{#if isKeyFile(a)}
									<Tooltip content={t("pgp.importKey")}>
										{#snippet triggerChild(props)}
											<IconButton {...props} variant="ghost" size="sm" aria-label={t("pgp.importKey")} onclick={() => pgp.importAttachment(m, a)}><KeyRound size={15} /></IconButton>
										{/snippet}
									</Tooltip>
								{/if}
								<Tooltip content={isDesktop ? t("attachment.open") : t("attachment.preview")}>
									{#snippet triggerChild(props)}
										<IconButton {...props} variant="ghost" size="sm" aria-label={t("attachment.open")} onclick={() => openAttachment(m.folder, m.uid, a.part, m.account)}><ExternalLink size={15} /></IconButton>
									{/snippet}
								</Tooltip>
								<Tooltip content={t("attachment.download")}>
									{#snippet triggerChild(props)}
										<IconButton {...props} variant="ghost" size="sm" aria-label={t("attachment.download")} onclick={() => saveAttachment(m.folder, m.uid, a.part, m.account)}><Download size={15} /></IconButton>
									{/snippet}
								</Tooltip>
							</li>
						{/each}
					</ul>
				</section>
			{/if}
		</div>
	{/if}
</div>

{#if lightbox >= 0 && lightboxItems.length}
	<Lightbox open items={lightboxItems} index={lightbox} onclose={() => (lightbox = -1)} />
{/if}

{#if m?.unsubscribeInfo}
	<UnsubscribeDialog message={m} bind:open={unsubscribeOpen} />
{/if}

<Dialog open={mail.source !== null} title={t("action.viewSource")} size="xl" onOpenChange={(o) => !o && (mail.source = null)}>
	<pre class="lm-source">{mail.source}</pre>
</Dialog>

<style>
	.lm-reader {
		flex: 1;
		min-height: 0;
	}
	.lm-reader__empty {
		flex: 1;
		display: grid;
		place-items: center;
		padding: var(--ca-space-8);
	}
	.lm-reader {
		container-type: inline-size;
	}
	.lm-reader__loading {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-5);
		padding: var(--ca-space-8);
	}
	.lm-reader__bar {
		gap: var(--ca-space-0-5);
		overflow-x: auto;
		scrollbar-width: none;
	}
	.lm-reader__more {
		flex-shrink: 0;
		width: var(--lm-control);
		height: var(--lm-control);
		display: grid;
		place-items: center;
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-reader__more:hover {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-reader__scroll {
		background: var(--ca-surface-base);
	}
	.lm-reader__head {
		padding: var(--ca-space-6) var(--ca-space-7) var(--ca-space-4);
	}
	.lm-reader__subject {
		display: flex;
		align-items: flex-start;
		gap: var(--ca-space-3-5);
	}
	.lm-reader__marks {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--ca-space-2-5);
		margin-top: var(--ca-space-2);
	}
	.lm-reader__subject h1 {
		flex: 1;
		margin: 0;
		font-size: var(--ca-font-size-xl);
		line-height: var(--ca-line-height-tight);
		font-weight: 700;
		overflow-wrap: anywhere;
	}
	.lm-reader__flag {
		border: 0;
		background: transparent;
		padding: var(--ca-space-1-5);
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-reader__flag--on {
		color: var(--lm-flag);
	}
	.lm-reader__flag--on :global(svg) {
		fill: currentColor;
	}
	.lm-reader__sender {
		display: flex;
		align-items: center;
		gap: var(--ca-space-4);
		margin-top: var(--ca-space-4-5);
	}
	.lm-reader__who {
		flex: 1;
		min-width: 0;
		display: flex;
		flex-direction: column;
	}
	.lm-reader__from {
		display: flex;
		align-items: baseline;
		gap: var(--ca-space-2);
		min-width: 0;
		flex-wrap: wrap;
	}
	.lm-addr {
		border: 0;
		min-height: var(--lm-tool-sm);
		padding: 0;
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		font-weight: 650;
		cursor: pointer;
	}
	.lm-addr:hover {
		text-decoration: underline;
	}
	.lm-reader__to {
		text-align: left;
		border: 0;
		padding: var(--ca-space-1) 0;
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		font-size: var(--ca-font-size-button);
		cursor: pointer;
		max-width: 100%;
	}
	.lm-reader__date {
		flex-shrink: 0;
		color: var(--ca-text-secondary);
		font-size: var(--ca-font-size-button);
	}
	.lm-reader__details {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: var(--ca-space-1-5) var(--ca-space-4-5);
		margin: var(--ca-space-4) 0 0;
		padding: var(--ca-space-3-5) var(--ca-space-4);
		background: var(--ca-surface-sunken);
		font-size: var(--ca-font-size-button);
	}
	.lm-reader__details dt {
		color: var(--ca-text-secondary);
	}
	.lm-reader__details dd {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.lm-banner {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--ca-space-2-5);
		margin: 0 var(--ca-space-7) var(--ca-space-3-5);
		padding: var(--ca-space-2-5) var(--ca-space-4);
		border: 1px solid var(--lm-edge-frame);
		border-left: var(--lm-accent) solid var(--lm-signal);
		background: var(--ca-surface-sunken);
		font-size: var(--ca-font-size-button);
	}
	.lm-banner--quiet {
		border-left-color: var(--lm-edge-frame);
	}
	.lm-banner--danger {
		border-color: var(--lm-danger);
		border-left-color: var(--lm-danger);
		color: var(--ca-text-primary);
	}
	.lm-banner--danger :global(svg) {
		color: var(--lm-danger);
	}
	.lm-banner--warn {
		border-left-color: var(--lm-flag);
	}
	.lm-headers {
		margin: 0 var(--ca-space-7) var(--ca-space-4);
		font-size: var(--ca-font-size-body2);
		font-family: var(--ca-font-mono);
		border-collapse: collapse;
	}
	.lm-headers th {
		text-align: left;
		vertical-align: top;
		padding: var(--ca-space-0-5) var(--ca-space-3-5) var(--ca-space-0-5) 0;
		white-space: nowrap;
		color: var(--ca-text-secondary);
	}
	.lm-headers td {
		overflow-wrap: anywhere;
	}
	.lm-reader__nobody {
		padding: 0 var(--ca-space-7);
	}
	.lm-thread {
		margin: 0 var(--ca-space-7) var(--ca-space-4);
		border: 1px solid var(--ca-edge-surface);
	}
	.lm-thread__toggle {
		width: 100%;
		display: flex;
		align-items: center;
		gap: var(--ca-space-2-5);
		padding: var(--ca-space-2-5) var(--ca-space-4);
		border: 0;
		background: var(--ca-surface-sunken);
		color: var(--ca-text-primary);
		font: inherit;
		font-size: var(--ca-font-size-button);
		font-weight: 600;
		cursor: pointer;
		text-align: left;
	}
	.lm-thread__list {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.lm-thread__item {
		width: 100%;
		display: grid;
		grid-template-columns: minmax(var(--lm-thread-from-min), var(--lm-thread-from-max)) 1fr auto;
		gap: var(--ca-space-3-5);
		align-items: center;
		padding: var(--ca-space-2-5) var(--ca-space-4);
		border: 0;
		border-top: 1px solid var(--ca-edge-separator);
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		font-size: var(--ca-font-size-button);
		text-align: left;
		cursor: pointer;
	}
	.lm-thread__item:hover {
		background: var(--lm-row-hover);
	}
	.lm-thread__item--current {
		background: var(--lm-row-open);
		color: var(--ca-text-primary);
	}
	.lm-thread__item--unread {
		color: var(--ca-text-primary);
		font-weight: 650;
	}
	.lm-thread__date {
		white-space: nowrap;
	}
	.lm-thumbs {
		display: flex;
		flex-wrap: wrap;
		gap: var(--ca-space-2-5);
		margin-bottom: var(--ca-space-3-5);
	}
	.lm-thumb {
		width: var(--lm-thumb-w);
		height: var(--lm-thumb-h);
		padding: 0;
		border: 1px solid var(--lm-edge-frame);
		background: var(--ca-surface-sunken);
		cursor: zoom-in;
		overflow: hidden;
	}
	.lm-thumb img {
		width: 100%;
		height: 100%;
		object-fit: cover;
		display: block;
	}
	.lm-files {
		margin: var(--ca-space-2-5) var(--ca-space-7) var(--ca-space-10);
		border-top: 1px solid var(--ca-edge-separator);
		padding-top: var(--ca-space-4);
	}
	.lm-files__head {
		font-size: var(--ca-font-size-button);
		font-weight: 650;
		margin-bottom: var(--ca-space-2-5);
	}
	.lm-files__list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(var(--lm-file-min-w), 1fr));
		gap: var(--ca-space-2-5);
	}
	.lm-file {
		display: flex;
		align-items: center;
		gap: var(--ca-space-3-5);
		padding: var(--ca-space-2-5) var(--ca-space-2) var(--ca-space-2-5) var(--ca-space-3-5);
		border: 1px solid var(--lm-edge-frame);
		background: var(--ca-surface-sunken);
		color: var(--ca-text-secondary);
	}
	.lm-file__info {
		flex: 1;
		min-width: 0;
		display: flex;
		flex-direction: column;
	}
	.lm-file__name {
		color: var(--ca-text-primary);
		font-weight: 600;
		font-size: var(--ca-font-size-button);
	}
	.lm-source {
		margin: 0;
		max-height: 70vh;
		overflow: auto;
		font-size: var(--ca-font-size-body2);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	/* By the pane's own width: the reader can be narrow in a wide window. */
	@container (max-width: 520px) {
		.lm-hide-narrow {
			display: none;
		}
	}
	@container (max-width: 400px) {
		.lm-hide-phone {
			display: none;
		}
		.lm-reader__head {
			padding: var(--ca-space-4-5) var(--ca-space-4-5) var(--ca-space-3-5);
		}
		.lm-banner,
		.lm-files {
			margin-left: var(--ca-space-4-5);
			margin-right: var(--ca-space-4-5);
		}
	}
</style>
