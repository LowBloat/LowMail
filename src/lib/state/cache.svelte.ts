/**
 * The local copy of the mail (the engine's `cache.rs`): whether it is on,
 * its size and settings, and the offline state it makes possible. Offline,
 * the saved mail is shown and actions that need the server are turned off
 * (not queued): `blocked()` says so instead of running them.
 */
import { toast } from "@codeatlasdev/ui";
import { call } from "../api";
import { errorText, t } from "../i18n/index.svelte";
import type { CacheStatus } from "../types";
import { app } from "./app.svelte";

class CacheState {
	status = $state<CacheStatus | null>(null);
	busy = $state(false);
	/** The engine could not reach the mail server (lists say so, and the
	 * `connection` event); not the web page losing its event stream. */
	serverDown = $state(false);

	get enabled() {
		return !!this.status?.enabled;
	}

	/** The server cannot be reached and the list shows the saved mail. */
	get offline() {
		return this.enabled && this.serverDown;
	}

	async load() {
		try {
			this.status = await call<CacheStatus>("cache.status");
			this.serverDown = this.status.offline;
			if (this.status.offline) app.online = false;
		} catch {
			this.status = null;
		}
	}

	async configure(patch: { enabled?: boolean; maxMb?: number }) {
		this.busy = true;
		try {
			this.status = await call<CacheStatus>("cache.configure", patch);
		} catch (e) {
			toast.error(errorText(e));
		} finally {
			this.busy = false;
		}
	}

	async clear() {
		this.busy = true;
		try {
			this.status = await call<CacheStatus>("cache.clear");
			toast.success(t("cache.cleared"));
		} catch (e) {
			toast.error(errorText(e));
		} finally {
			this.busy = false;
		}
	}

	/** Offline: says that the action needs the server and returns true. */
	blocked(): boolean {
		if (!this.offline) return false;
		toast.info(t("cache.offlineAction"));
		return true;
	}
}

export const cache = new CacheState();
