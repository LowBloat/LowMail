<script lang="ts">
	/**
	 * The search box: operators with autocomplete (a combobox: ArrowDown or
	 * Ctrl+Space opens the list, Enter or Tab picks, Escape closes), the
	 * filter panel kept in sync with the text, and saving the search.
	 */
	import { Button, Checkbox, Popover, Select, Switch } from "@codeatlasdev/ui";
	import { BookmarkPlus, Search, SlidersHorizontal, Sparkles, X } from "@lucide/svelte";
	import { tick } from "svelte";
	import { call } from "../../api";
	import { t } from "../../i18n/index.svelte";
	import { folderPathLabel } from "../../format";
	import { mail } from "../../state/mail.svelte";
	import { searches } from "../../state/searches.svelte";
	import { labels } from "../../state/labels.svelte";
	import { applySuggestion, folderValue, fromPanel, parseQuery, quoteValue, suggest, toPanel, type PanelState, type QueryError, type Suggestion, type SuggestResult } from "../../search-query";
	import type { Address, SearchScope } from "../../types";
	import { ai } from "../../state/ai.svelte";
	import AiSearch from "./AiSearch.svelte";

	const listId = "lm-search-suggestions";
	const errorId = "lm-search-errors";

	let text = $state("");
	let scope = $state<SearchScope>("headers");
	let errors = $state<QueryError[]>([]);
	let input: HTMLInputElement | undefined = $state();
	let found = $state<SuggestResult | null>(null);
	let contacts = $state<Suggestion[]>([]);
	let active = $state(-1);
	let filterOpen = $state(false);
	let residual = $state("");
	let contactTimer: ReturnType<typeof setTimeout> | undefined;
	let contactSeq = 0;

	const searching = $derived(!!mail.query || mail.searchEverywhere);
	const panel = $derived(toPanel(text));
	const items = $derived([...(found?.items ?? []), ...contacts]);
	const expanded = $derived(items.length > 0);
	const folderValues = $derived(mail.folders.filter((f) => f.selectable).map((f) => ({ value: folderValue(f), label: folderPathLabel(f, mail.folders) })));

	// The running search shows in the box (a saved search, a folder change).
	$effect(() => {
		text = mail.query;
		scope = mail.filter.scope;
		errors = [];
	});

	$effect(() => {
		const focus = () => input?.focus();
		window.addEventListener("lm:search", focus);
		return () => window.removeEventListener("lm:search", focus);
	});

	const scopes: { value: SearchScope; label: string }[] = $derived([
		{ value: "headers", label: t("search.scope.headers") },
		{ value: "from", label: t("search.scope.from") },
		{ value: "to", label: t("search.scope.to") },
		{ value: "subject", label: t("search.scope.subject") },
		{ value: "body", label: t("search.scope.body") },
		{ value: "everything", label: t("search.scope.everything") },
	]);

	function errorText(e: QueryError): string {
		const v = { term: e.term };
		switch (e.code) {
			case "missingValue":
				return t("searchOps.error.missingValue", v);
			case "badDate":
				return t("searchOps.error.badDate", v);
			case "badAge":
				return t("searchOps.error.badAge", v);
			case "badSize":
				return t("searchOps.error.badSize", v);
			case "badIs":
				return t("searchOps.error.badIs", v);
			case "badHas":
				return t("searchOps.error.badHas", v);
			case "inPlacement":
				return t("searchOps.error.inPlacement", v);
			case "unbalanced":
				return t("searchOps.error.unbalanced", v);
			case "danglingOr":
				return t("searchOps.error.danglingOr", v);
			case "noFolder":
				return t("searchOps.error.noFolder", v);
			case "noLabel":
				return t("searchOps.error.noLabel", v);
		}
	}

	function closeSuggestions() {
		found = null;
		contacts = [];
		active = -1;
		clearTimeout(contactTimer);
		contactSeq++;
	}

	function updateSuggestions(explicit = false) {
		if (!input) return;
		text = input.value;
		const caret = input.selectionStart ?? text.length;
		found = suggest(text, caret, { folders: folderValues, labels: labels.list.map((l) => l.name), explicit });
		active = -1;
		contacts = [];
		clearTimeout(contactTimer);
		const lookup = found.contacts;
		const mine = ++contactSeq;
		if (!lookup) return;
		contactTimer = setTimeout(async () => {
			try {
				const list = await call<Address[]>("compose.suggest", { query: lookup.query });
				if (mine !== contactSeq) return;
				contacts = list
					.filter((a) => !a.email.startsWith("group:"))
					.slice(0, 8)
					.map((a) => ({ insert: `${lookup.op}:${quoteValue(a.email)} `, label: a.name ? `${a.name} <${a.email}>` : a.email, hint: "", more: false }));
			} catch {
				contacts = [];
			}
		}, 150);
	}

	async function accept(item: Suggestion) {
		if (!found) return;
		const next = applySuggestion(text, found, item);
		text = next.text;
		errors = [];
		await tick();
		input?.focus();
		input?.setSelectionRange(next.caret, next.caret);
		if (item.more) updateSuggestions();
		else closeSuggestions();
	}

	function run() {
		closeSuggestions();
		errors = mail.runQuery(text, scope);
	}

	function clear() {
		text = "";
		errors = [];
		closeSuggestions();
		if (searching) mail.clearSearch();
	}

	function onKeydown(e: KeyboardEvent) {
		const n = items.length;
		if (e.key === "ArrowDown") {
			e.preventDefault();
			if (!n) updateSuggestions(true);
			else active = (active + 1) % n;
		} else if (e.key === "ArrowUp" && n) {
			e.preventDefault();
			active = active <= 0 ? n - 1 : active - 1;
		} else if (e.key === " " && e.ctrlKey) {
			e.preventDefault();
			updateSuggestions(true);
		} else if (e.key === "Tab" && n && !e.shiftKey) {
			e.preventDefault();
			void accept(items[Math.max(0, active)]);
		} else if (e.key === "Enter") {
			e.preventDefault();
			if (n && active >= 0) void accept(items[active]);
			else run();
		} else if (e.key === "Escape") {
			e.stopPropagation();
			if (n) closeSuggestions();
			else if (text || searching) clear();
			else input?.blur();
		}
	}

	/** The AI assistant's search, put in the box for the user to run or edit. */
	async function fromAi(query: string) {
		text = query;
		errors = parseQuery(text, new Date(), labels.list).errors;
		await tick();
		input?.focus();
	}

	async function save() {
		const parsed = parseQuery(text, new Date(), labels.list);
		if (parsed.errors.length) {
			errors = parsed.errors;
			return;
		}
		await searches.saveAs(text, scope);
	}

	// ---- filter panel ----

	function openFilters() {
		closeSuggestions();
		residual = panel.text;
		filterOpen = true;
	}

	/** One control of the panel changed: the text follows. */
	function setField<K extends keyof PanelState>(field: K, value: PanelState[K]) {
		const current = fromPanel({ ...panel, text: residual });
		text = fromPanel({ ...toPanel(current), [field]: value });
		residual = toPanel(text).text;
		errors = [];
	}

	function onResidualInput(e: Event & { currentTarget: HTMLInputElement }) {
		residual = e.currentTarget.value;
		text = fromPanel({ ...panel, text: residual });
		errors = [];
	}

	function resetFilters() {
		text = "";
		residual = "";
		scope = "headers";
		errors = [];
	}

	function applyFilters() {
		filterOpen = false;
		run();
	}
</script>

<div class="lm-searchbox">
	<div class="lm-search" class:lm-search--invalid={errors.length > 0}>
		<Search size={15} />
		<input
			bind:this={input}
			bind:value={text}
			type="search"
			autocomplete="off"
			spellcheck="false"
			placeholder={t("search.placeholder")}
			aria-label={t("search.placeholder")}
			role="combobox"
			aria-expanded={expanded}
			aria-controls={listId}
			aria-autocomplete="list"
			aria-activedescendant={active >= 0 ? `${listId}-${active}` : undefined}
			aria-invalid={errors.length > 0}
			aria-describedby={errors.length ? errorId : undefined}
			oninput={() => ((errors = []), updateSuggestions())}
			onclick={() => updateSuggestions()}
			onkeydown={onKeydown}
			onblur={closeSuggestions}
		/>
		{#if text.trim()}
			<button type="button" class="lm-search__tool" aria-label={t("savedSearch.save")} title={t("savedSearch.save")} onclick={save}><BookmarkPlus size={15} /></button>
		{/if}
		{#if searching || text}
			<button type="button" class="lm-search__tool" aria-label={t("search.clear")} title={t("search.clear")} onclick={clear}><X size={14} /></button>
		{/if}
		{#if ai.enabled}
			<button type="button" class="lm-search__tool" aria-label={t("ai.searchTitle")} title={t("ai.searchTitle")} onclick={() => window.dispatchEvent(new CustomEvent("lm:ai-search"))}><Sparkles size={15} /></button>
		{/if}
		<Popover bind:open={filterOpen} side="bottom" align="end">
			{#snippet triggerChild(props)}
				<button {...props} type="button" class="lm-search__tool" class:lm-search__tool--on={searching} aria-label={t("search.filters")} title={t("search.filters")} onclick={openFilters}><SlidersHorizontal size={15} /></button>
			{/snippet}
			<form class="lm-filters" onsubmit={(e) => (e.preventDefault(), applyFilters())}>
				<label class="lm-filters__field">
					<span>{t("search.text")}</span>
					<input class="lm-input" type="search" value={residual} oninput={onResidualInput} />
				</label>
				<Select label={t("search.scope.label")} size="sm" value={scope} options={scopes} onchange={(v) => (scope = v as SearchScope)} />
				<div class="lm-filters__row">
					<label class="lm-filters__field">
						<span>{t("search.since")}</span>
						<input class="lm-input" type="date" value={panel.after ?? ""} onchange={(e) => setField("after", e.currentTarget.value || null)} />
					</label>
					<label class="lm-filters__field">
						<span>{t("searchOps.panel.before")}</span>
						<input class="lm-input" type="date" value={panel.before ?? ""} onchange={(e) => setField("before", e.currentTarget.value || null)} />
					</label>
				</div>
				<Checkbox label={t("search.unread")} checked={panel.unread} onchange={(c) => setField("unread", c)} />
				<Checkbox label={t("search.flagged")} checked={panel.flagged} onchange={(c) => setField("flagged", c)} />
				<Checkbox label={t("search.answered")} checked={panel.answered} onchange={(c) => setField("answered", c)} />
				<Checkbox label={t("searchOps.panel.attachment")} checked={panel.attachment} onchange={(c) => setField("attachment", c)} />
				<Switch label={t("search.allFolders")} checked={panel.everywhere} onchange={(c) => setField("everywhere", c)} />
				<p class="lm-filters__tip lm-hint">{t("searchOps.panel.tip")}</p>
				<div class="lm-filters__actions">
					<Button variant="ghost" size="sm" onclick={resetFilters}>{t("search.reset")}</Button>
					<Button variant="filled" size="sm" type="submit">{t("search.apply")}</Button>
				</div>
			</form>
		</Popover>
	</div>
	{#if expanded}
		<ul class="lm-suggest" id={listId} role="listbox" aria-label={t("searchOps.suggestions")}>
			{#each items as item, i (item.insert + i)}
				<li
					id="{listId}-{i}"
					class="lm-suggest__item"
					class:lm-suggest__item--active={i === active}
					role="option"
					aria-selected={i === active}
					tabindex="-1"
					onmousedown={(e) => (e.preventDefault(), void accept(item))}
					onmouseenter={() => (active = i)}
				>
					<span class="lm-suggest__label lm-ellipsis">{item.label}</span>
					{#if item.hint}<span class="lm-hint lm-ellipsis">{t(item.hint)}</span>{/if}
				</li>
			{/each}
		</ul>
	{/if}
	{#if errors.length}
		<ul class="lm-search__errors" id={errorId} role="alert">
			{#each errors as e, i (i)}
				<li>{errorText(e)}</li>
			{/each}
		</ul>
	{/if}
	<AiSearch onresult={fromAi} />
</div>

<style>
	.lm-searchbox {
		position: relative;
	}
	.lm-search {
		display: flex;
		align-items: center;
		gap: var(--ca-space-2);
		height: var(--lm-control);
		padding: 0 var(--ca-space-0-5) 0 var(--ca-space-3);
		border: 1px solid var(--ca-outline-default);
		background: var(--ca-surface-sunken);
		color: var(--ca-text-secondary);
	}
	.lm-search:focus-within {
		border-color: var(--ca-outline-strong);
		background: var(--ca-surface-base);
	}
	.lm-search--invalid,
	.lm-search--invalid:focus-within {
		border-color: var(--lm-danger);
	}
	.lm-search input {
		flex: 1;
		min-width: 0;
		border: 0;
		outline: none;
		background: transparent;
		color: var(--ca-text-primary);
		font: inherit;
	}
	.lm-search input::-webkit-search-cancel-button {
		display: none;
	}
	.lm-search__tool {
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
	.lm-search__tool:hover {
		background: var(--lm-row-hover);
		color: var(--ca-text-primary);
	}
	.lm-search__tool--on {
		color: var(--ca-brand-text);
		box-shadow: inset 0 calc(-1 * var(--lm-stroke)) 0 var(--lm-signal);
	}
	.lm-search__errors {
		margin: var(--ca-space-1-5) 0 0;
		padding: 0;
		list-style: none;
		color: var(--lm-danger);
		font-size: var(--ca-font-size-body2);
	}
	.lm-suggest {
		position: absolute;
		left: 0;
		right: 0;
		top: calc(var(--lm-control) + var(--ca-space-1));
		z-index: 20;
		max-height: var(--lm-suggest-max-h);
		overflow-y: auto;
		margin: 0;
		padding: var(--ca-space-1-5) 0;
		list-style: none;
		background: var(--ca-surface-raised, var(--ca-surface-base));
		border: 1px solid var(--ca-outline-strong);
	}
	.lm-suggest__item {
		display: flex;
		align-items: baseline;
		gap: var(--ca-space-2-5);
		padding: var(--ca-space-2) var(--ca-space-3-5);
		color: var(--ca-text-primary);
		cursor: pointer;
	}
	.lm-suggest__item--active {
		background: var(--lm-row-open);
	}
	.lm-suggest__label {
		flex-shrink: 0;
		max-width: 60%;
		font-family: var(--ca-font-mono, monospace);
		font-size: var(--ca-font-size-button);
	}
	.lm-filters {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-3-5);
		width: var(--lm-filters-w);
		padding: var(--ca-space-1-5);
	}
	.lm-filters__row {
		display: flex;
		gap: var(--ca-space-2-5);
	}
	.lm-filters__field {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-1-5);
		flex: 1;
		min-width: 0;
		font-size: var(--ca-font-size-body2);
		color: var(--ca-text-secondary);
	}
	.lm-filters__tip {
		margin: 0;
		font-size: var(--ca-font-size-caption);
	}
	.lm-filters__actions {
		display: flex;
		justify-content: flex-end;
		gap: var(--ca-space-2-5);
	}
</style>
