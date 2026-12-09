/**
 * dav: calendars and contacts on a CalDAV/CardDAV server (`dav.*` and
 * `agenda.*`, crates/lowmail-core/src/dav). The engine syncs by itself (a
 * second after sign-in, every five minutes and after the contacts change;
 * on the web while a session is signed in); this keeps its status for
 * Settings, Contacts and the Agenda, and bumps `calendarVersion` /
 * `contactsVersion` when a sync or a write changed them.
 */
import { toast } from "@codeatlasdev/ui";
import { CalendarDays, RefreshCw } from "@lucide/svelte";
import { call } from "../api";
import { registry } from "../commands";
import type { DavSettings, DavStatus, EventInput, Occurrence } from "../dav";
import { errorText, t } from "../i18n/index.svelte";
import { app } from "./app.svelte";
import { mail } from "./mail.svelte";

class Dav {
	status = $state<DavStatus | null>(null);
	/** A sync started here is running. */
	syncing = $state(false);
	calendarVersion = $state(0);
	contactsVersion = $state(0);
	private token = 0;

	get available() {
		return !!this.status?.available;
	}

	get enabled() {
		return !!this.status?.enabled;
	}

	/** The calendars new events can go to (shown and writable). */
	get writable() {
		return (this.status?.calendars ?? []).filter((c) => c.shown && !c.readonly);
	}

	calendar(href: string) {
		return this.status?.calendars.find((c) => c.href === href) ?? null;
	}

	async load() {
		const token = ++this.token;
		try {
			const status = await call<DavStatus>("dav.status");
			if (token === this.token) this.status = status;
		} catch {
			// Shown again with the next change.
		}
	}

	async configure(settings: DavSettings) {
		this.status = await call<DavStatus>("dav.configure", { settings });
		this.calendarVersion++;
	}

	/** Syncs now; a failure is in the status (and said, when `announce`). */
	async sync(announce = false) {
		if (this.syncing) return;
		this.syncing = true;
		try {
			this.status = await call<DavStatus>("dav.sync");
			if (announce) {
				if (this.status.error) toast.error(t("dav.syncFailed"), { description: errorText(this.status.error) });
				else toast.success(t("dav.synced"));
			}
		} catch (e) {
			if (announce) toast.error(errorText(e));
		} finally {
			this.syncing = false;
		}
	}

	async events(from: number, to: number): Promise<Occurrence[]> {
		const answer = await call<{ events: Occurrence[]; status: DavStatus }>("agenda.events", { from, to });
		this.status = answer.status;
		return answer.events;
	}

	async save(event: EventInput, href: string | null, calendar: string | null) {
		await call<{ href: string }>("agenda.save", { event, href, calendar });
		this.calendarVersion++;
	}

	async remove(href: string) {
		await call("agenda.delete", { href });
		this.calendarVersion++;
	}
}

export const dav = new Dav();

mail.onMailEvent((e) => {
	if (e.type !== "davChanged") return;
	void dav.load();
	if (e.calendar) dav.calendarVersion++;
	if (e.contacts) dav.contactsVersion++;
});

app.onAccountOpen(() => {
	dav.status = null;
	return dav.load();
});

registry.register([
	{
		id: "go.agenda",
		group: "go",
		label: () => t("agenda.go"),
		keywords: ["agenda", "calendar", "calendário", "events", "eventos", "schedule"],
		icon: CalendarDays,
		when: () => dav.available && app.view !== "agenda",
		run: async () => {
			const { go } = await import("../navigation");
			go("agenda");
		},
	},
	{
		id: "dav.sync",
		group: "go",
		label: () => t("dav.syncNow"),
		keywords: ["sync", "sincronizar", "caldav", "carddav", "calendar", "contacts", "contatos"],
		icon: RefreshCw,
		when: () => dav.enabled && !dav.syncing,
		run: () => dav.sync(true),
	},
]);
