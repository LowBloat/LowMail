/** Opening and saving what a message carries, from its buttons and menus. A
 * failure is said: a click that does nothing looks like a broken button. */
import { toast } from "@codeatlasdev/ui";
import * as api from "./api";
import { errorDetail, errorText } from "./i18n/index.svelte";

const told =
	<A extends unknown[]>(action: (...args: A) => Promise<unknown>) =>
	(...args: A): Promise<unknown> =>
		action(...args).catch((e) => toast.error(errorText(e), { description: errorDetail(e) }));

export const openAttachment = told(api.openAttachment);
export const saveAttachment = told(api.saveAttachment);
export const saveMessage = told(api.saveMessage);
