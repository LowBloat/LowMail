/**
 * Palette commands of labels, snooze and scheduled sending
 * (labels-snooze-schedule). Registered as one provider by palette-commands.ts.
 */
import { AlarmClock, AlarmClockOff, CalendarClock, Tag, Tags } from "@lucide/svelte";
import type { Command } from "./commands";
import { t } from "./i18n/index.svelte";
import { app } from "./state/app.svelte";
import { compose } from "./state/compose.svelte";
import { labels } from "./state/labels.svelte";
import { mail, parseKey } from "./state/mail.svelte";
import { scheduled } from "./state/scheduled.svelte";

/** Message commands apply on the mail screen with messages to act on. */
const hasTargets = () => app.view === "mail" && !compose.visible && !mail.listless && mail.targets.length > 0;
const inSnoozed = () => {
	const snoozed = mail.folderByRole("snoozed")?.path;
	return !!snoozed && mail.targets.every((k) => parseKey(k).folder === snoozed);
};

export function labelSnoozeScheduleCommands(): Command[] {
	const out: Command[] = [
		{
			id: "message.labels",
			group: "message",
			label: () => t("labels.apply"),
			keywords: ["label", "etiqueta", "marcador", "tag", "categoria"],
			hint: "L",
			icon: Tag,
			when: hasTargets,
			run: () => window.dispatchEvent(new CustomEvent("lm:labels")),
		},
		{
			id: "message.snooze",
			group: "message",
			label: () => t("snooze.menu"),
			keywords: ["snooze", "adiar", "later", "depois", "remind", "lembrar"],
			hint: "B",
			icon: AlarmClock,
			when: hasTargets,
			run: () => window.dispatchEvent(new CustomEvent("lm:snooze")),
		},
		{
			id: "message.unsnooze",
			group: "message",
			label: () => t("snooze.unsnooze"),
			keywords: ["snooze", "adiar", "unsnooze"],
			icon: AlarmClockOff,
			when: () => hasTargets() && inSnoozed(),
			run: () => mail.unsnooze(),
		},
		{
			id: "go.scheduled",
			group: "go",
			label: () => t("scheduled.go"),
			keywords: ["scheduled", "agendadas", "send later", "enviar depois", "programadas"],
			badge: () => scheduled.count || undefined,
			icon: CalendarClock,
			when: () => !scheduled.showing,
			run: () => scheduled.open(),
		},
		{
			id: "labels.new",
			group: "mail",
			label: () => t("labels.new"),
			keywords: ["label", "etiqueta", "marcador", "tag"],
			icon: Tags,
			when: () => labels.loaded && labels.canCreate,
			run: () => labels.startCreate(),
		},
	];
	for (const l of labels.list) {
		out.push({
			id: `label:${l.id}`,
			group: "folders",
			label: () => t("labels.showNamed", { name: l.name }),
			keywords: [l.name, "label", "etiqueta"],
			icon: Tag,
			run: () => {
				if (compose.visible) compose.hide();
				labels.show(l);
			},
		});
		out.push({
			id: `label-apply:${l.id}`,
			group: "message",
			label: () => (labels.mark(l, mail.targets) === "all" ? t("labels.removeNamed", { name: l.name }) : t("labels.applyNamed", { name: l.name })),
			keywords: [l.name, "label", "etiqueta"],
			icon: Tag,
			searchOnly: true,
			when: hasTargets,
			run: () => labels.toggle(l),
		});
	}
	return out;
}
