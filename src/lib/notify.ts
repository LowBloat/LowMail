/** New-mail notifications: native on the desktop, the Notification API in browsers. */
import { desktop, isDesktop } from "./api";

let asked = false;

/** `tag`: a notification replaces the one before with the same tag. */
export async function notify(title: string, body: string, onClick?: () => void, tag = "lowmail-new") {
	if (typeof document !== "undefined" && document.hasFocus()) return;
	if (isDesktop) {
		await desktop.invoke("notify", { title, body, tag });
		return;
	}
	if (!("Notification" in window)) return;
	if (Notification.permission === "default" && !asked) {
		asked = true;
		await Notification.requestPermission();
	}
	if (Notification.permission !== "granted") return;
	const note = new Notification(title, { body, icon: "./favicon.svg", tag });
	note.onclick = () => {
		window.focus();
		onClick?.();
		note.close();
	};
}

/** Asks for permission from a user gesture (the settings switch). */
export async function requestNotificationPermission(): Promise<boolean> {
	if (isDesktop) return desktop.invoke<boolean>("notifications_allowed");
	if (!("Notification" in window)) return false;
	return (await Notification.requestPermission()) === "granted";
}
