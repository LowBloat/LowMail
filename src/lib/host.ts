/**
 * The desktop host: calls to the Go backend, its events, the window and the
 * app itself, through the Wails runtime. The same build serves the webmail,
 * where there is no host: the runtime installs listeners as it loads, so it
 * is imported only when something here is called.
 */

/** Whether the page runs inside the native app, on a computer or on Android.
 * Wails serves the interface from wails.localhost (Windows, Android) or the
 * wails: scheme (macOS, Linux, iOS). */
export const isDesktop = isNativePage(typeof location === "undefined" ? undefined : location);
/** The native app on a phone or tablet: no window frame, no self-update. */
export const isMobile = isDesktop && isMobileAgent(navigator.userAgent);

/** Which system draws the frame around the title bar of the page. */
export const windowOs = osOf(typeof navigator === "undefined" ? "" : navigator.platform);

export function osOf(platform: string): "windows" | "macos" | "linux" {
	if (/Mac/.test(platform)) return "macos";
	return /Win/.test(platform) ? "windows" : "linux";
}

export function isNativePage(page: Pick<Location, "hostname" | "protocol"> | undefined): boolean {
	return !!page && (page.hostname === "wails.localhost" || page.protocol === "wails:");
}

export function isMobileAgent(userAgent: string): boolean {
	return /Android|iPhone|iPad|iPod/i.test(userAgent);
}

const INVOKE = "github.com/LowBloat/LowMail/internal/desktop.Service.Invoke";

const runtime = () => import("@wailsio/runtime");

/** Calls a backend command with named arguments. Errors arrive as the
 * backend's error object ({ kind, message, detail?, code? }). */
export async function invoke<T>(command: string, args: Record<string, unknown> = {}): Promise<T> {
	const { Call } = await runtime();
	try {
		return (await Call.ByName(INVOKE, command, args)) as T;
	} catch (e) {
		throw backendError(e);
	}
}

interface ErrorObject {
	kind: string;
	message: string;
}

function isErrorObject(e: unknown): e is ErrorObject {
	return !!e && typeof e === "object" && typeof (e as ErrorObject).kind === "string" && typeof (e as ErrorObject).message === "string";
}

/** The backend's error inside what the runtime throws: the cause of its error
 * or, on Android, whose bridge passes text only, JSON in the message. */
export function backendError(e: unknown): ErrorObject {
	const { cause, message } = (e && typeof e === "object" ? e : {}) as { cause?: unknown; message?: unknown };
	if (isErrorObject(cause)) return cause;
	const text = typeof message === "string" ? message : String(e);
	const json = text.indexOf("{");
	if (json >= 0) {
		try {
			const parsed: unknown = JSON.parse(text.slice(json));
			if (isErrorObject(parsed)) return parsed;
		} catch {
			// Plain text with a brace in it.
		}
	}
	return { kind: "internal", message: text };
}

export type Unlisten = () => void;

/** Listens to an event of the backend. */
export async function listen<T>(event: string, handler: (data: T) => void): Promise<Unlisten> {
	const { Events } = await runtime();
	return Events.On(event, (e) => handler(e.data as T));
}

export function getVersion(): Promise<string> {
	return invoke<string>("app_version");
}

export async function exitApp(): Promise<void> {
	const { Application } = await runtime();
	await Application.Quit();
}

/** The main window, for the title bar drawn by the page. */
export const appWindow = {
	minimize: async () => (await runtime()).Window.Minimise(),
	toggleMaximize: async () => (await runtime()).Window.ToggleMaximise(),
	close: async () => (await runtime()).Window.Close(),
	isMaximized: async () => (await runtime()).Window.IsMaximised(),
	/** Calls `handler` after the window is resized, maximized or restored. */
	async onResized(handler: () => void): Promise<Unlisten> {
		const { Events } = await runtime();
		const { WindowDidResize, WindowMaximise, WindowUnMaximise, WindowRestore } = Events.Types.Common;
		const off = [WindowDidResize, WindowMaximise, WindowUnMaximise, WindowRestore].map((event) => Events.On(event, handler));
		return () => off.forEach((unlisten) => unlisten());
	},
	async onFocusChanged(handler: (focused: boolean) => void): Promise<Unlisten> {
		const { Events } = await runtime();
		const off = [
			Events.On(Events.Types.Common.WindowFocus, () => handler(true)),
			Events.On(Events.Types.Common.WindowLostFocus, () => handler(false)),
		];
		return () => off.forEach((unlisten) => unlisten());
	},
};
