<script lang="ts">
	import { MediaQuery } from "svelte/reactivity";
	import { Button, DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuItem, DropdownMenuLabel, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuSeparator, IconButton, Select, Spinner, Tooltip, formatDate, toast } from "@codeatlasdev/ui";
	import { CalendarClock, Ellipsis, File as FileIcon, MailQuestionMark, Minus, Paperclip, Send, Sparkles, Trash2, X } from "@lucide/svelte";
	import { isDesktop, uploadFromDisk } from "../../api";
	import { compose } from "../../state/compose.svelte";
	import { unified } from "../../state/unified.svelte";
	import { FOLLOW_UP_DAYS, FOLLOW_UP_PRESETS, afterDays, choiceOf } from "../../followup";
	import { i18n, t } from "../../i18n/index.svelte";
	import { size, whenText } from "../../format";
	import type { Priority } from "../../types";
	import RecipientField from "./RecipientField.svelte";
	import Editor from "./Editor.svelte";
	import WhenDialog from "../mail/WhenDialog.svelte";
	import { SCHEDULE_PRESETS, presets } from "../../timing";
	import { ai } from "../../state/ai.svelte";
	import ComposeAi from "./ComposeAi.svelte";
	import ComposePgp from "./ComposePgp.svelte";

	/** The action bar of a phone has no room for every action: some move to its menu. */
	const phone = new MediaQuery("max-width: 599.98px");
	let fileInput: HTMLInputElement | undefined = $state();
	let laterChoices = $state(presets(SCHEDULE_PRESETS));
	let pickingLater = $state(false);
	let editor: Editor | undefined = $state();
	let toField: RecipientField | undefined = $state();
	let ccField: RecipientField | undefined = $state();
	let bccField: RecipientField | undefined = $state();
	let plain: HTMLTextAreaElement | undefined = $state();

	// Actions (send, save, close) take the last keystrokes from the editor.
	$effect(() => {
		compose.flushEditor = () => editor?.flush();
		compose.takeRecipients = () => [toField, ccField, bccField].flatMap((f) => f?.take() ?? []);
		return () => (compose.flushEditor = compose.takeRecipients = null);
	});
	let dragging = $state(false);
	let dragDepth = 0;

	const d = $derived(compose.draft);
	const title = $derived.by(() => {
		switch (d?.mode) {
			case "reply":
			case "replyAll":
				return t("compose.title.reply");
			case "forward":
			case "forwardAttachment":
				return t("compose.title.forward");
			case "draft":
				return t("compose.title.draft");
			default:
				return t("compose.newMessage");
		}
	});
	const identityOptions = $derived(compose.identities.map((i) => ({ value: i.id, label: i.name ? `${i.name} <${i.email}>` : i.email })));
	// unified-followup: the account a reply from "All inboxes" goes out from,
	// and "Remind me if nobody replies".
	const fromAccount = $derived(compose.account ? unified.chip(compose.account) : null);
	const followUp = $derived(choiceOf(d?.followUp));
	let pickingFollowUp = $state(false);

	function setFollowUp(value: string) {
		if (!d) return;
		if (value === "custom") pickingFollowUp = true;
		else d.followUp = value === "off" ? null : afterDays(Number(value));
	}
	const status = $derived(
		compose.saving ? t("compose.saving") : compose.savedAt ? t("compose.savedAt", { time: formatDate(compose.savedAt, i18n.dateLocale, { hour: "2-digit", minute: "2-digit" }) }) : "",
	);

	function onKeydown(e: KeyboardEvent) {
		const ctrl = e.ctrlKey || e.metaKey;
		// Not from a dialog over the message: the AI assistant's instruction
		// takes Ctrl+Enter to generate, never to send.
		if (e.target instanceof Element && e.target.closest('[role="dialog"]')) return;
		if (ctrl && e.key === "Enter") {
			e.preventDefault();
			void compose.send();
		} else if (ctrl && e.key.toLowerCase() === "s") {
			e.preventDefault();
			void compose.save();
		}
	}

	async function attach() {
		if (isDesktop) {
			try {
				const ups = await uploadFromDisk(compose.account);
				for (const u of ups) compose.attach(u);
			} catch (e) {
				toast.error(String((e as Error).message ?? e));
			}
		} else fileInput?.click();
	}

	function onDragEnter(e: DragEvent) {
		if (!e.dataTransfer?.types.includes("Files")) return;
		dragDepth++;
		dragging = true;
	}

	function onDragLeave() {
		dragDepth = Math.max(0, dragDepth - 1);
		if (!dragDepth) dragging = false;
	}

	function onDrop(e: DragEvent) {
		dragDepth = 0;
		dragging = false;
		const files = Array.from(e.dataTransfer?.files ?? []);
		if (!files.length) return;
		e.preventDefault();
		void compose.addFiles(files);
	}

	/** Files may be dropped anywhere on the message. The native app's runtime,
	 * which hears this event further out, would refuse them. */
	function onDragOver(e: DragEvent) {
		if (!e.dataTransfer?.types.includes("Files")) return;
		e.preventDefault();
		e.stopPropagation();
	}
</script>

<svelte:window onkeydown={onKeydown} />

{#if d}
	<div
		class="lm-pane lm-compose"
		role="region"
		aria-label={title}
		ondragenter={onDragEnter}
		ondragleave={onDragLeave}
		ondragover={onDragOver}
		ondrop={onDrop}
	>
		<div class="lm-bar" data-ca-audit-ignore="text-zoom: the subject is under it">
			<span class="lm-bar__title">{title}</span>
			<span class="lm-hint lm-compose__status" aria-live="polite">{status}</span>
			<span class="lm-spacer"></span>
			<Tooltip content={t("compose.minimize")}>
				{#snippet triggerChild(props)}
					<IconButton {...props} variant="ghost" size="sm" aria-label={t("compose.minimize")} onclick={() => compose.hide()}><Minus size={16} /></IconButton>
				{/snippet}
			</Tooltip>
			<Tooltip content={t("compose.close")}>
				{#snippet triggerChild(props)}
					<IconButton {...props} variant="ghost" size="sm" aria-label={t("compose.close")} onclick={() => compose.closeAsking()}><X size={16} /></IconButton>
				{/snippet}
			</Tooltip>
		</div>

		<div class="lm-compose__fields">
			{#if fromAccount}
				<div class="lm-compose__row" data-testid="compose-account">
					<span class="lm-compose__label">{t("unified.fromAccount")}</span>
					<span class="lm-label" data-color={fromAccount.color}>{fromAccount.text}</span>
					<span class="lm-ellipsis">{fromAccount.title}</span>
				</div>
			{/if}
			{#if compose.identities.length > 1}
				<div class="lm-compose__row">
					<span class="lm-compose__label">{t("compose.from")}</span>
					<div class="lm-compose__value">
						<Select size="sm" value={d.identityId ?? compose.defaultIdentity?.id ?? ""} options={identityOptions} aria-label={t("compose.from")} onchange={(v) => compose.setIdentity(v)} />
					</div>
				</div>
			{/if}
			<div class="lm-compose__to">
				<div class="lm-compose__grow"><RecipientField bind:this={toField} label={t("compose.to")} bind:addresses={d.to} autofocus={d.to.length === 0} /></div>
				<div class="lm-compose__toggles">
					{#if !compose.showCc}<button type="button" class="lm-link" onclick={() => (compose.showCc = true)}>{t("compose.cc")}</button>{/if}
					{#if !compose.showBcc}<button type="button" class="lm-link" onclick={() => (compose.showBcc = true)}>{t("compose.bcc")}</button>{/if}
				</div>
			</div>
			{#if compose.showCc}<RecipientField bind:this={ccField} label={t("compose.cc")} bind:addresses={d.cc} />{/if}
			{#if compose.showBcc}<RecipientField bind:this={bccField} label={t("compose.bcc")} bind:addresses={d.bcc} />{/if}
			<div class="lm-compose__row">
				<label class="lm-compose__label" for="lm-subject">{t("compose.subject")}</label>
				<input id="lm-subject" class="lm-compose__subject" bind:value={d.subject} autocomplete="off" />
			</div>
		</div>
		<ComposePgp />

		{#if d.attachments.length || compose.uploading.length}
			<ul class="lm-compose__files" aria-label={t("message.attachments")}>
				{#each d.attachments as a, i (i)}
					<li class="lm-attach">
						<FileIcon size={15} />
						<span class="lm-ellipsis" title={a.filename}>{a.filename}</span>
						<span class="lm-hint">{size(a.size)}</span>
						<button type="button" class="lm-attach__x" aria-label={t("compose.removeAttachment", { name: a.filename })} onclick={() => compose.removeAttachment(a)}><X size={13} /></button>
					</li>
				{/each}
				{#each compose.uploading as u (u.id)}
					<li class="lm-attach lm-attach--busy">
						<Spinner size={13} />
						<span class="lm-ellipsis">{u.name}</span>
						<span class="lm-hint">{u.sent === undefined ? size(u.size) : `${Math.round((u.sent / u.size) * 100)}%`}</span>
					</li>
				{/each}
			</ul>
		{/if}

		<div class="lm-compose__body">
			{#if d.html !== null}
				<Editor bind:this={editor} html={d.html ?? ""} version={compose.bodyVersion} onchange={(h) => d && (d.html = h)} onkeydown={onKeydown} onfiles={(files) => compose.addFiles(files)} placeholder={t("compose.bodyPlaceholder")} />
			{:else}
				<textarea bind:this={plain} class="lm-compose__plain" bind:value={d.text} spellcheck="true" aria-label={t("editor.body")} placeholder={t("compose.bodyPlaceholder")}></textarea>
			{/if}
		</div>

		<div class="lm-compose__actions">
			<Button variant="filled" loading={compose.sending} onclick={() => compose.send()}>
				{#snippet leading()}<Send size={15} />{/snippet}
				{t("compose.send")}
			</Button>
			<!-- labels-snooze-schedule: send later, at a date and time. -->
			<DropdownMenu side="top" align="start" onOpenChange={(o) => o && (laterChoices = presets(SCHEDULE_PRESETS))}>
				{#snippet triggerChild(props)}
					<IconButton {...props} variant="outlined" aria-label={t("scheduled.schedule")} title={t("scheduled.schedule")} disabled={compose.sending}><CalendarClock size={16} /></IconButton>
				{/snippet}
				<DropdownMenuLabel>{t("scheduled.schedule")}</DropdownMenuLabel>
				{#each laterChoices as p (p.id)}
					<DropdownMenuItem onclick={() => compose.schedule(p.at)}>{t(`when.${p.id}`)} · {whenText(p.at)}</DropdownMenuItem>
				{/each}
				<DropdownMenuSeparator />
				<DropdownMenuItem onclick={() => (pickingLater = true)}>{t("when.pick")}</DropdownMenuItem>
				{#if !isDesktop}
					<DropdownMenuSeparator />
					<DropdownMenuLabel>{t("scheduled.ruleWebShort")}</DropdownMenuLabel>
				{/if}
			</DropdownMenu>
			<Tooltip content={t("compose.attach")}>
				{#snippet triggerChild(props)}
					<IconButton {...props} variant="outlined" aria-label={t("compose.attach")} onclick={attach}><Paperclip size={16} /></IconButton>
				{/snippet}
			</Tooltip>
			{#if ai.enabled}
				<DropdownMenu side="top" align="start">
					{#snippet triggerChild(props)}
						<IconButton {...props} variant="outlined" aria-label={t("ai.menu")} title={t("ai.menu")}><Sparkles size={16} /></IconButton>
					{/snippet}
					<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:ai-draft"))}>{t(d.mode === "reply" || d.mode === "replyAll" ? "ai.draftReply" : "ai.draftNew")}</DropdownMenuItem>
					<DropdownMenuItem onclick={() => window.dispatchEvent(new CustomEvent("lm:ai-rewrite"))}>{t("ai.rewrite")}</DropdownMenuItem>
				</DropdownMenu>
			{/if}
			<!-- unified-followup: "Remind me if nobody replies". -->
			<DropdownMenu side="top" align="start">
				{#snippet triggerChild(props)}
					<IconButton {...props} variant={followUp === "off" ? "outlined" : "filled"} aria-label={t("followup.ask")} title={followUp === "off" ? t("followup.ask") : t("followup.askOn")} data-testid="compose-followup">
						<MailQuestionMark size={16} />
					</IconButton>
				{/snippet}
				<DropdownMenuLabel>{t("followup.ask")}</DropdownMenuLabel>
				<DropdownMenuRadioGroup value={followUp} onValueChange={setFollowUp}>
					<DropdownMenuRadioItem value="off">{t("followup.off")}</DropdownMenuRadioItem>
					{#each FOLLOW_UP_DAYS as n (n)}
						<DropdownMenuRadioItem value={`${n}`}>{t("followup.afterDays", { n })}</DropdownMenuRadioItem>
					{/each}
					<DropdownMenuRadioItem value="custom">{d.followUp?.at ? whenText(d.followUp.at) : t("when.pick")}</DropdownMenuRadioItem>
				</DropdownMenuRadioGroup>
				<DropdownMenuSeparator />
				<DropdownMenuLabel>{isDesktop ? t("followup.ruleDesktopShort") : t("followup.ruleWebShort")}</DropdownMenuLabel>
			</DropdownMenu>
			{#if !phone.current}
				<Button variant="ghost" loading={compose.saving} onclick={() => compose.save()}>{t("compose.saveDraft")}</Button>
			{/if}
			<span class="lm-spacer"></span>
			<DropdownMenu side="top" align="end">
				{#snippet triggerChild(props)}
					<button {...props} type="button" class="lm-ghost-btn" aria-label={t("compose.options")}><Ellipsis size={16} /> <span class="lm-hide-phone">{t("compose.options")}</span></button>
				{/snippet}
				<DropdownMenuLabel>{t("compose.priority")}</DropdownMenuLabel>
				<DropdownMenuRadioGroup value={d.priority} onValueChange={(v: string) => d && (d.priority = v as Priority)}>
					<DropdownMenuRadioItem value="high">{t("priority.high")}</DropdownMenuRadioItem>
					<DropdownMenuRadioItem value="normal">{t("priority.normal")}</DropdownMenuRadioItem>
					<DropdownMenuRadioItem value="low">{t("priority.low")}</DropdownMenuRadioItem>
				</DropdownMenuRadioGroup>
				<DropdownMenuSeparator />
				<DropdownMenuCheckboxItem checked={d.requestReceipt} onCheckedChange={(c) => d && (d.requestReceipt = c)}>{t("compose.requestReceipt")}</DropdownMenuCheckboxItem>
				<DropdownMenuCheckboxItem checked={d.html !== null} onCheckedChange={(c) => compose.setHtml(c)}>{t("compose.richText")}</DropdownMenuCheckboxItem>
				{#if phone.current}
					<DropdownMenuSeparator />
					<DropdownMenuItem onclick={() => compose.save()}>{t("compose.saveDraft")}</DropdownMenuItem>
					<DropdownMenuItem onclick={() => compose.discard()}>{t("compose.discard.action")}</DropdownMenuItem>
				{/if}
			</DropdownMenu>
			{#if !phone.current}
				<Tooltip content={t("compose.discard.action")}>
					{#snippet triggerChild(props)}
						<IconButton {...props} variant="ghost" aria-label={t("compose.discard.action")} onclick={() => compose.discard()}><Trash2 size={16} /></IconButton>
					{/snippet}
				</Tooltip>
			{/if}
		</div>

		<input
			bind:this={fileInput}
			type="file"
			multiple
			hidden
			onchange={(e) => {
				const input = e.currentTarget as HTMLInputElement;
				void compose.addFiles(Array.from(input.files ?? []));
				input.value = "";
			}}
		/>

		{#if dragging}
			<div class="lm-compose__drop" aria-hidden="true">{t("compose.dropFiles")}</div>
		{/if}
	</div>
	<ComposeAi {editor} {plain} />
{:else if compose.loading}
	<div class="lm-compose__loading"><Spinner size={24} label={t("app.loading")} /></div>
{/if}

<WhenDialog
	bind:open={pickingLater}
	title={t("scheduled.schedule")}
	notice={isDesktop ? t("scheduled.ruleDesktop") : t("scheduled.ruleWeb")}
	ids={SCHEDULE_PRESETS}
	confirmLabel={t("scheduled.scheduleAction")}
	onpick={(at) => void compose.schedule(at)}
/>

<WhenDialog
	bind:open={pickingFollowUp}
	title={t("followup.ask")}
	description={t("followup.askHint")}
	notice={isDesktop ? t("followup.ruleDesktop") : t("followup.ruleWeb")}
	ids={FOLLOW_UP_PRESETS}
	confirmLabel={t("followup.set")}
	onpick={(at) => d && (d.followUp = { at })}
/>

<style>
	.lm-compose {
		position: relative;
		flex: 1;
		min-height: 0;
	}
	.lm-compose__status {
		margin-left: var(--ca-space-2-5);
	}
	.lm-compose__fields {
		padding: 0 var(--ca-space-5);
		flex-shrink: 0;
	}
	.lm-compose__row {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2-5);
		min-height: var(--lm-field-row);
		border-bottom: 1px solid var(--ca-edge-separator);
	}
	/* The line of the row shows the focus: a ring would box the text in. */
	.lm-compose__row:has(.lm-compose__subject:focus) {
		border-bottom-color: var(--ca-edge-focus);
	}
	.lm-compose__label {
		flex: 0 0 var(--lm-label-w);
		color: var(--ca-text-secondary);
		font-size: var(--ca-font-size-button);
	}
	.lm-compose__value {
		flex: 1;
		max-width: var(--lm-from-max-w);
	}
	.lm-compose__to {
		display: flex;
		align-items: flex-start;
	}
	.lm-compose__grow {
		flex: 1;
		min-width: 0;
	}
	.lm-compose__toggles {
		display: flex;
		gap: var(--ca-space-3-5);
		padding: var(--ca-space-3-5) 0 0 var(--ca-space-3-5);
		border-bottom: 1px solid var(--ca-edge-separator);
		align-self: stretch;
	}
	.lm-link {
		border: 0;
		padding: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		font-size: var(--ca-font-size-button);
		cursor: pointer;
	}
	.lm-link:hover {
		color: var(--ca-text-primary);
		text-decoration: underline;
	}
	.lm-compose__subject {
		flex: 1;
		min-width: 0;
		height: var(--lm-control-lg);
		border: 0;
		outline-color: transparent;
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
		font-size: var(--ca-font-size-dialog);
		font-weight: 600;
	}
	.lm-compose__files {
		display: flex;
		flex-wrap: wrap;
		gap: var(--ca-space-2);
		margin: 0;
		padding: var(--ca-space-2-5) var(--ca-space-5) 0;
		list-style: none;
	}
	.lm-attach {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2);
		max-width: var(--lm-attach-max-w);
		height: var(--lm-tool-wide);
		padding: 0 var(--ca-space-1-5) 0 var(--ca-space-2-5);
		border: 1px solid var(--lm-edge-frame);
		background: var(--ca-surface-sunken);
		font-size: var(--ca-font-size-button);
	}
	.lm-attach--busy {
		opacity: 0.7;
		padding-right: var(--ca-space-3-5);
	}
	.lm-attach__x {
		display: grid;
		place-items: center;
		width: var(--lm-tool-sm);
		height: var(--lm-tool-sm);
		border: 0;
		background: transparent;
		color: var(--ca-text-secondary);
		cursor: pointer;
	}
	.lm-attach__x:hover {
		color: var(--lm-danger);
	}
	.lm-compose__body {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
		padding: var(--ca-space-3-5) var(--ca-space-5);
	}
	.lm-compose__plain {
		flex: 1;
		min-height: var(--lm-plain-min-h);
		resize: none;
		padding: var(--ca-space-4) var(--ca-space-4-5);
		border: 1px solid var(--ca-edge-boundary);
		background: var(--ca-surface-base);
		color: var(--ca-text-primary);
		font-family: var(--ca-font-mono);
		font-size: var(--ca-font-size-button);
		line-height: 1.55;
		outline-color: transparent;
	}
	.lm-compose__plain:focus {
		border-color: var(--ca-edge-focus);
	}
	.lm-compose__actions {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2-5);
		padding: var(--ca-space-2-5) var(--ca-space-5) var(--ca-space-4);
		flex-shrink: 0;
	}
	.lm-compose__drop {
		position: absolute;
		inset: 0;
		z-index: 10;
		display: grid;
		place-items: center;
		background: color-mix(in oklab, var(--lm-signal) 18%, transparent);
		border: var(--lm-stroke) dashed var(--ca-edge-boundary);
		font-size: var(--ca-font-size-h4);
		font-weight: 700;
		pointer-events: none;
	}
	.lm-compose__loading {
		flex: 1;
		display: grid;
		place-items: center;
	}
	@media (max-width: 599.98px) {
		.lm-hide-phone {
			display: none;
		}
		/* With the assistant's button too, the options (save, discard) were off the screen. */
		.lm-compose__actions {
			flex-wrap: wrap;
			gap: var(--ca-space-1-5);
			padding-inline: var(--ca-space-2-5);
		}
	}
</style>
