/**
 * Automatic updates from GitHub Releases. The app checks shortly after it
 * opens, every minute and whenever the window comes back. A copy that
 * can update itself (Windows installer, macOS app, writable AppImage, .deb or
 * .rpm) downloads the signed update in the background; once it is verified and
 * ready, the rail offers "restart to update", which installs it right away.
 * Other formats (Arch package, portable copy) get a download link.
 */
import { desktop, isDesktop, isMobile } from "../api";
import { getVersion, listen } from "../host";
import { errorDetail, errorText, t } from "../i18n/index.svelte";
import { openLink } from "../open-link";

export interface UpdatePolicy {
	/** installer, appimage, deb, rpm, package, portable or mobile. */
	channel: string;
	canInstall: boolean;
	target: string | null;
}

interface AvailableUpdate {
	version: string;
	notes: string;
}

/** Payload of the backend's `update-progress` event. */
interface UpdateProgress {
	version: string;
	received: number;
	/** Null when the server does not send the size. */
	total: number | null;
}

const RELEASES_URL = "https://github.com/LowBloat/LowMail/releases/latest";
const FIRST_CHECK_MS = 5_000;
/** The manifest is a small file on GitHub; checking every minute means a new
 * release reaches open windows within a minute of being published. */
const CHECK_EVERY_MS = 60 * 1000;
/** Focus comes and goes quickly; at most one extra check per this long. */
const FOCUS_GAP_MS = 15 * 1000;
/** A check that hangs (a network that changed under it, a sleeping laptop)
 * would otherwise keep every later check waiting. The backend gives up after
 * 30 seconds, and limits downloads as well. */
const CHECK_TIMEOUT_MS = 40 * 1000;

function withTimeout<T>(work: Promise<T>, ms: number): Promise<T> {
	let timer: ReturnType<typeof setTimeout>;
	const limit = new Promise<never>((_, reject) => (timer = setTimeout(() => reject(new Error("timed out")), ms)));
	return Promise.race([work, limit]).finally(() => clearTimeout(timer));
}

class Updates {
	currentVersion = $state("");
	policy = $state<UpdatePolicy | null>(null);
	available = $state<AvailableUpdate | null>(null);
	checking = $state(false);
	/** Downloading in the background, before anyone asked. */
	downloading = $state(false);
	/** Downloaded and verified: a restart installs it. */
	ready = $state(false);
	installing = $state(false);
	/** Download progress from 0 to 1, or null when the size is unknown. */
	progress = $state<number | null>(null);
	error = $state<string | null>(null);
	dialogOpen = $state(false);
	/** Set after a check the user asked for found nothing new. */
	upToDate = $state(false);
	private timer: ReturnType<typeof setInterval> | undefined;
	private lastCheck = 0;
	private prefetching: Promise<void> | null = null;

	/** Self-update exists in the desktop app only. */
	get supported() {
		return isDesktop && !isMobile;
	}

	/** The rail and Settings offer the update once it is ready (or when it is manual). */
	get offered(): boolean {
		return this.available !== null && !this.downloading;
	}

	/** "Restart to update" once downloaded, "Update to" otherwise. */
	get label(): string {
		if (!this.available) return "";
		return t(this.ready ? "updates.ready" : "updates.available", { version: this.available.version });
	}

	/** Why this copy cannot update itself, shown next to the download link. */
	get manualHint(): string | null {
		if (!this.policy || this.policy.canInstall) return null;
		const known = ["package", "appimage"];
		return t(`updates.manual.${known.includes(this.policy.channel) ? this.policy.channel : "portable"}`);
	}

	/** Starts background checks; safe to call once at startup. */
	start() {
		if (!this.supported || this.timer) return;
		getVersion()
			.then((v) => (this.currentVersion = v))
			.catch(() => {});
		void listen<UpdateProgress>("update-progress", ({ received, total }) => {
			if (this.downloading || this.installing) this.progress = total ? Math.min(1, received / total) : null;
		});
		setTimeout(() => this.check(false), FIRST_CHECK_MS);
		this.timer = setInterval(() => this.check(false), CHECK_EVERY_MS);
		const checkSoon = () => {
			if (Date.now() - this.lastCheck > FOCUS_GAP_MS) void this.check(false);
		};
		window.addEventListener("focus", checkSoon);
		// The window can come back from the tray or another desktop without focus.
		document.addEventListener("visibilitychange", () => {
			if (document.visibilityState === "visible") checkSoon();
		});
	}

	/** `interactive`: the user asked, so report "up to date" and errors. */
	async check(interactive: boolean): Promise<void> {
		if (!this.supported) return;
		if (this.checking || this.downloading || this.installing) {
			// Still downloading what was found: show it rather than nothing.
			if (interactive && this.available) this.dialogOpen = true;
			return;
		}
		this.checking = true;
		this.lastCheck = Date.now();
		if (interactive) this.error = null;
		this.upToDate = false;
		try {
			this.policy ??= await desktop.invoke<UpdatePolicy>("update_policy");
			const update = await withTimeout(desktop.invoke<AvailableUpdate | null>("update_check"), CHECK_TIMEOUT_MS);
			if (!update) {
				this.available = null;
				this.ready = false;
				if (interactive) this.upToDate = true;
				return;
			}
			if (interactive) this.dialogOpen = true;
			// Already found this one: nothing to do until the restart. A background
			// download that failed is not repeated every minute; installing from
			// the dialog downloads it again.
			if (this.available?.version === update.version) return;
			this.ready = false;
			this.available = update;
			if (this.policy.canInstall) this.prefetching = this.prefetch(update.version);
		} catch {
			// GitHub unreachable, or no release yet.
			if (interactive) this.error = t("updates.checkFailed");
		} finally {
			this.checking = false;
		}
	}

	/** Downloads and verifies in the background; the rail changes once it is ready. */
	private async prefetch(version: string): Promise<void> {
		this.downloading = true;
		this.progress = null;
		try {
			await this.fetch(version);
		} catch {
			// The dialog falls back to download-and-install in one go.
		} finally {
			this.downloading = false;
			this.prefetching = null;
			if (!this.installing) this.progress = null;
		}
	}

	private async fetch(version: string): Promise<void> {
		const got = await desktop.invoke<AvailableUpdate>("update_download", { version });
		// A newer release may have come out since the check.
		if (this.available?.version !== got.version) this.available = got;
		this.ready = true;
	}

	async install(): Promise<void> {
		if (!this.available || !this.policy?.canInstall || this.installing) return;
		this.installing = true;
		this.error = null;
		try {
			// Clicked while the background download runs: let it finish first.
			if (this.prefetching) await this.prefetching;
			if (!this.ready) {
				this.progress = null;
				await this.fetch(this.available.version);
			}
			this.progress = 1;
			// Installing ends the app: messages held for "undo send" go out first,
			// and none is held from now on (again if the install fails).
			await desktop.invoke("outbox_close").catch(() => {});
			try {
				await desktop.invoke("update_install");
			} catch (e) {
				await desktop.invoke("outbox_open").catch(() => {});
				throw e;
			}
		} catch (e) {
			const detail = errorDetail(e);
			this.error = errorText(e) + (detail ? ` (${detail})` : "");
			this.installing = false;
		}
	}

	download() {
		void openLink(RELEASES_URL);
	}
}

export const updates = new Updates();
