/** Opens links wherever they are: in messages, in the composer and in the app's own texts. */
import { openExternal } from "./api";
import { errorText, t } from "./i18n/index.svelte";
import { clickedLink, followLink } from "./links";
import { compose } from "./state/compose.svelte";
import { confirm, showAddress } from "./state/dialogs.svelte";

/** Opens a web, phone or SMS address outside the app. A click that does
 * nothing cannot be told from a broken link, so a failure shows the address
 * to copy. */
export async function openLink(url: string): Promise<void> {
	try {
		await openExternal(url);
	} catch (e) {
		void showAddress({ title: t("link.failed"), description: t("link.failedText", { error: errorText(e) }), address: url });
	}
}

export interface FollowOptions {
	/** The site the link's text shows, when the engine found it to be another
	 * one (`data-lm-link-host`). */
	shownHost?: string | null;
	/** Goes to a place in the same message. */
	anchor?: (id: string) => void;
}

/** Follows a link: the composer for e-mail addresses, the browser for the rest. */
export function follow(href: string, { shownHost = null, anchor }: FollowOptions = {}): Promise<void> {
	return followLink(href, shownHost, {
		anchor: (id) => anchor?.(id),
		mail: (url) => compose.mailto(url),
		confirm: (shown, actual) =>
			confirm({
				title: t("trust.link.title"),
				description: t("trust.link.text", { shown, actual }),
				confirmLabel: t("trust.link.open"),
				cancelLabel: t("action.cancel"),
				destructive: true,
			}),
		open: openLink,
		refused: (address) => void showAddress({ title: t("link.refused"), description: t("link.refusedText"), address }),
	});
}

/** For the page's own clicks (`click` and `auxclick`): links to other places
 * go through `follow`, so they never open inside the native app. Addresses of
 * the app itself (downloads, the provider sign-in) keep the browser's way. */
export function followPageLink(e: MouseEvent) {
	const href = clickedLink(e)?.getAttribute("href") ?? "";
	if (e.defaultPrevented || !/^([a-z][a-z0-9+.-]*:|\/\/)/i.test(href) || /^blob:/i.test(href)) return;
	e.preventDefault();
	void follow(href);
}
