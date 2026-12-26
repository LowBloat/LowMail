/**
 * Interface text in Portuguese (Brazil), English and Vietnamese.
 * `t("key", { n: 2 })` reads the current language reactively; `{name}`
 * placeholders are filled from the second argument. Plural forms use
 * `key.one` / `key.other`.
 */
import { registerLocale, setLocale } from "@codeatlasdev/ui";
import { en } from "./en";
import { pt } from "./pt";
import { vi } from "./vi";
import { viComponents } from "./vi-components";

export type Lang = "pt-BR" | "en" | "vi";
export type Dict = Record<string, string>;

interface Language {
	/** Its own name, for the settings. */
	name: string;
	dict: Dict;
	dateLocale: string;
	/** The first column of the agenda's month (0: Sunday). */
	weekStart: number;
}

export const languages: Record<Lang, Language> = {
	"pt-BR": { name: "Português (Brasil)", dict: pt, dateLocale: "pt-BR", weekStart: 0 },
	en: { name: "English", dict: en, dateLocale: "en-US", weekStart: 0 },
	vi: { name: "Tiếng Việt", dict: vi, dateLocale: "vi-VN", weekStart: 1 },
};

// The component library has the other two.
registerLocale("vi", viComponents);

/** The first of the reader's languages the interface has; Portuguese without one. */
export function pickLanguage(wanted: readonly string[]): Lang {
	const known = Object.keys(languages) as Lang[];
	for (const tag of wanted) {
		const base = tag?.toLowerCase().split("-")[0];
		const found = known.find((l) => l.split("-")[0] === base);
		if (found) return found;
	}
	return "pt-BR";
}

function detect(): Lang {
	return pickLanguage(typeof navigator !== "undefined" ? (navigator.languages ?? [navigator.language]) : []);
}

class I18n {
	lang = $state<Lang>(detect());

	set(choice: "auto" | Lang) {
		this.lang = choice === "auto" ? detect() : choice;
		try {
			setLocale(this.lang);
		} catch {
			// The component library may not know the language; it keeps its own.
		}
		if (typeof document !== "undefined") document.documentElement.lang = this.lang;
	}

	get dateLocale() {
		return languages[this.lang].dateLocale;
	}

	get weekStart() {
		return languages[this.lang].weekStart;
	}
}

export const i18n = new I18n();

export function t(key: string, vars?: Record<string, string | number>): string {
	const { dict } = languages[i18n.lang];
	let text: string | undefined;
	if (vars && typeof vars.n === "number") {
		const form = vars.n === 1 ? "one" : "other";
		text = dict[`${key}.${form}`] ?? pt[`${key}.${form}`];
	}
	text ??= dict[key] ?? pt[key] ?? key;
	if (vars) {
		text = text.replace(/\{(\w+)\}/g, (m, name) => (name in vars ? String(vars[name]) : m));
	}
	return text;
}

/** Translates an engine error kind, keeping the server's detail aside. */
export function errorText(e: unknown): string {
	if (e && typeof e === "object" && "kind" in e) {
		const kind = (e as { kind: string }).kind;
		// A specific cause has its own text (`error.code.oauthRevoked`).
		const code = (e as { code?: string }).code;
		if (code) {
			const text = t(`error.code.${code}`);
			if (text !== `error.code.${code}`) return text;
		}
		const key = `error.${kind}`;
		const translated = t(key);
		const message = (e as { message?: string }).message ?? "";
		if (kind === "invalid" || kind === "notFound" || kind === "tooLarge") {
			// Validation messages from the engine are specific; show them.
			return i18n.lang === "en" || !message ? message || translated : translated + (message ? ` (${message})` : "");
		}
		return translated !== key ? translated : message;
	}
	return e instanceof Error ? e.message : String(e);
}

export function errorDetail(e: unknown): string | undefined {
	return e && typeof e === "object" && "detail" in e ? ((e as { detail?: string }).detail ?? undefined) : undefined;
}
