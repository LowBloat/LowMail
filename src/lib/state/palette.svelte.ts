/**
 * The command palette: whether it is open and the commands used lately
 * (kept in this browser, like the pane sizes).
 */
import { tick } from "svelte";
import { focusTextField, primeKeyboard } from "@codeatlasdev/ui/actions";
import { loadRecent, pushRecent, saveRecent } from "../commands";

const RECENT_KEY = "lowmail.palette.recent";

function storage(): Storage | undefined {
	try {
		return typeof localStorage === "undefined" ? undefined : localStorage;
	} catch {
		return undefined;
	}
}

/** Opened from the keyboard, a hardware keyboard is in use: the palette's field
 * gets the focus even on touch screens (tablets), where the palette leaves it
 * alone unless the on-screen keyboard was primed by a tap. */
async function focusField() {
	for (let i = 0; i < 10; i++) {
		await tick();
		const input = document.querySelector<HTMLInputElement>("dialog.ca-cmd-dialog[data-state='open'] input");
		if (input) {
			if (document.activeElement !== input) focusTextField(input, true);
			return;
		}
		await new Promise((resolve) => setTimeout(resolve, 16));
	}
}

class PaletteState {
	open = $state(false);
	recent = $state<string[]>(loadRecent(storage(), RECENT_KEY));

	/** From a tap or click: call in the click handler, so phones open their keyboard. */
	show() {
		if (this.open) return;
		primeKeyboard();
		this.open = true;
	}

	/** From the keyboard shortcut. */
	toggle() {
		this.open = !this.open;
		if (this.open) void focusField();
	}

	used(id: string) {
		this.recent = pushRecent(this.recent, id);
		saveRecent(storage(), RECENT_KEY, this.recent);
	}
}

export const palette = new PaletteState();
