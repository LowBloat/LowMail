/**
 * The command palette: whether it is open and the commands used lately
 * (kept in this browser, like the pane sizes).
 */
import { loadRecent, pushRecent, saveRecent } from "../commands";

const RECENT_KEY = "lowmail.palette.recent";

function storage(): Storage | undefined {
	try {
		return typeof localStorage === "undefined" ? undefined : localStorage;
	} catch {
		return undefined;
	}
}

class PaletteState {
	open = $state(false);
	recent = $state<string[]>(loadRecent(storage(), RECENT_KEY));

	toggle() {
		this.open = !this.open;
	}

	used(id: string) {
		this.recent = pushRecent(this.recent, id);
		saveRecent(storage(), RECENT_KEY, this.recent);
	}
}

export const palette = new PaletteState();
