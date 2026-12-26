<!--
	The command palette (Ctrl+K): the library's CommandPalette fed with the
	commands of `registry` that apply right now. The ranking is ours (fuzzy,
	recent first), so the palette's own filter is switched off with
	`minQueryLength` and the list is rebuilt from the query instead.
-->
<script lang="ts">
	import { CommandPalette, toast, type IconComponent, type IconProps, type NavModule } from "@codeatlasdev/ui";
	import { tick } from "svelte";
	import { Search } from "@lucide/svelte";
	import { isDesktop } from "../../api";
	import { rank, read, registry, type Command } from "../../commands";
	import { registerBuiltinCommands, searchMail } from "../../palette-commands";
	import { palette } from "../../state/palette.svelte";
	import { errorText, t } from "../../i18n/index.svelte";
	import PaletteRow from "./PaletteRow.svelte";

	registerBuiltinCommands();

	type RowProps = { icon?: Command["icon"]; context?: string; badge?: number; hint?: string };

	/** The palette renders `item.icon` with size and class only: bind the rest of the row to it. */
	function row(extra: RowProps): IconComponent {
		return ((internals: Parameters<IconComponent>[0], props: IconProps) => PaletteRow(internals, { ...props, ...extra })) as IconComponent;
	}

	const SEARCH_FOR = "palette:search-for";
	const shell = isDesktop ? "desktop" : "web";

	let query = $state("");
	/** The query the list on screen was built for. The palette keeps its
	 * selection on the same row when the list changes (it only clamps it), so
	 * after a keystroke the list is empty for one update: that puts the
	 * selection back on the first row, the best match, before anything paints. */
	let listedQuery = $state("");
	$effect(() => {
		const q = query;
		if (q !== listedQuery) void tick().then(() => (listedQuery = q));
	});
	/** Commands of the list on screen, by path. Plain values: written while deriving. */
	let shown = new Map<string, Command>();
	let lastModules: NavModule[] = [];

	function sectionLabel(id: string) {
		if (id === "recent") return t("palette.group.recent");
		if (id === "results") return t("palette.group.results");
		return registry.group(id)?.label() ?? id;
	}

	// Built only while open (commands read a lot of state); while the palette
	// plays its closing animation the last list stays on screen.
	const modules = $derived.by((): NavModule[] => {
		if (!palette.open) return lastModules;
		if (query !== listedQuery) return [];
		const q = query.trim();
		const sections = rank(registry, registry.available(shell), q, palette.recent);
		const byPath = new Map<string, Command>();
		const out: NavModule[] = sections.map((s) => ({
			id: s.id,
			label: sectionLabel(s.id),
			icon: Search,
			basePath: "",
			items: s.commands.map((c) => {
				byPath.set(c.id, c);
				const badge = c.badge === undefined ? undefined : read(c.badge);
				return {
					id: c.id,
					label: read(c.label),
					path: c.id,
					icon: row({ icon: c.icon, hint: c.hint, badge, context: s.id === "results" ? registry.group(c.group)?.label() : undefined }),
				};
			}),
		}));
		if (q) {
			// Whatever was typed can always be searched for in the mail.
			out.push({
				id: "search",
				label: t("palette.group.searchMail"),
				icon: Search,
				basePath: "",
				items: [{ id: SEARCH_FOR, label: t("palette.searchFor", { query: q }), path: SEARCH_FOR, icon: row({ icon: Search }) }],
			});
		}
		shown = byPath;
		lastModules = out;
		return out;
	});

	/** Counts openings, to tell "still open" from "opened again". */
	let session = 0;
	$effect(() => {
		if (palette.open) session++;
	});

	/** Resolves once the palette has closed and given the focus back (its exit
	 * animation over), so a command that opens a dialog or focuses a field
	 * keeps the focus. Timers, not animation frames: those stop in a hidden window. */
	async function closed(opened: number) {
		const deadline = Date.now() + 1500;
		while (Date.now() < deadline) {
			if (palette.open && session !== opened) return; // opened again meanwhile
			if (!palette.open && !document.querySelector("dialog.ca-cmd-dialog")) return;
			await new Promise((resolve) => setTimeout(resolve, 16));
		}
		// Enter closes on key up; a key up that never came (focus left the window) must not leave it open.
		if (palette.open && session === opened) palette.open = false;
	}

	/** A command is on its way: Enter held down repeats its key down, and each
	 * one would run the command again (deleting one message after another). */
	let running = false;

	async function onNavigate(path: string) {
		if (running) return;
		const opened = session;
		const q = query.trim();
		let run: () => unknown;
		const command = path === SEARCH_FOR ? undefined : shown.get(path);
		if (command) run = command.run;
		else if (path === SEARCH_FOR) run = () => searchMail(q);
		else return;
		running = true;
		try {
			// A click closes the palette before this runs; Enter closes it on key up.
			await closed(opened);
		} finally {
			// Closed: no more key downs reach it, and the next opening runs commands again.
			running = false;
		}
		// Remembered once closed: the recent list feeds the list on screen, which
		// would reorder under the highlight while Enter is still down.
		if (command) palette.used(command.id);
		try {
			await run();
		} catch (e) {
			toast.error(errorText(e));
		}
	}
</script>

<CommandPalette
	{modules}
	bind:open={palette.open}
	bind:query
	{onNavigate}
	shortcut={false}
	minQueryLength={Number.MAX_SAFE_INTEGER}
	data-ca-audit-ignore="text-zoom, target-size: the list of the kit's palette scrolls"
/>
