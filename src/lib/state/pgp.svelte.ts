/**
 * OpenPGP (the engine's `pgp/`): the account's keys and settings, the
 * correspondents' public keys, and unlocking. Passphrases go straight to
 * the engine and are never kept here; unlocked keys live in the engine's
 * memory only (on the web: the server's, for the session).
 */
import { toast } from "@codeatlasdev/ui";
import { call, saveText } from "../api";
import { errorDetail, errorText, t } from "../i18n/index.svelte";
import type { AttachmentInfo, Message, PgpOwnKey, PgpPublicKey, PgpReadiness, PgpSettings, PgpStatus, Upload } from "../types";
import { callFor } from "./mail.svelte";

interface UnlockRequest {
	/** The desktop account the key belongs to (the lists of every account). */
	account: string | null;
	fingerprint: string | null;
	resolve: (ok: boolean) => void;
}

/** Whether an attachment looks like an OpenPGP public key. */
export function isKeyFile(a: AttachmentInfo): boolean {
	const name = a.filename.toLowerCase();
	return a.contentType === "application/pgp-keys" || ((name.endsWith(".asc") || name.endsWith(".gpg")) && a.size < 1024 * 1024 && a.contentType !== "application/pgp-signature");
}

/** A fingerprint in groups of four, as people compare them. */
export function groupFingerprint(fp: string): string {
	return fp.replace(/(.{4})/g, "$1 ").trim();
}

class PgpState {
	status = $state<PgpStatus | null>(null);
	publicKeys = $state<PgpPublicKey[]>([]);
	busy = $state(false);
	/** The unlock dialog, when open. */
	unlocking = $state<UnlockRequest | null>(null);

	get keys(): PgpOwnKey[] {
		return this.status?.keys ?? [];
	}

	get settings(): PgpSettings {
		return this.status?.settings ?? { signAll: false, autocrypt: true, preferEncrypt: false, autoLockMinutes: 15 };
	}

	get hasKey() {
		return this.keys.length > 0;
	}

	get anyUnlocked() {
		return this.keys.some((k) => k.unlocked);
	}

	async load() {
		try {
			this.status = await call<PgpStatus>("pgp.status");
		} catch {
			this.status = null;
		}
	}

	async loadPublic() {
		try {
			this.publicKeys = await call<PgpPublicKey[]>("pgp.publicKeys");
		} catch (e) {
			toast.error(errorText(e));
		}
	}

	/** The key a correspondent's address has, if any. */
	publicKeyOf(email: string): PgpPublicKey | undefined {
		const e = email.toLowerCase();
		return this.publicKeys.find((k) => k.email === e);
	}

	private async run<T>(work: () => Promise<T>, success?: string): Promise<T | null> {
		this.busy = true;
		try {
			const out = await work();
			if (success) toast.success(success);
			return out;
		} catch (e) {
			toast.error(errorText(e));
			return null;
		} finally {
			this.busy = false;
		}
	}

	async saveSettings(patch: Partial<PgpSettings>) {
		const settings = { ...this.settings, ...patch };
		const status = await this.run(() => call<PgpStatus>("pgp.saveSettings", { settings }));
		if (status) this.status = status;
	}

	async generate(email: string, name: string, passphrase: string): Promise<boolean> {
		const ok = await this.run(() => call<PgpOwnKey>("pgp.generate", { email, name, passphrase }), t("pgp.generated"));
		await this.load();
		return !!ok;
	}

	async importSecret(armored: string, passphrase: string): Promise<boolean> {
		const ok = await this.run(() => call<PgpOwnKey>("pgp.importSecret", { armored, passphrase }), t("pgp.imported"));
		await this.load();
		return !!ok;
	}

	/** Unlocks with `passphrase`; the error (wrong passphrase) is handed back. */
	async unlock(passphrase: string, fingerprint: string | null = null, account: string | null = null): Promise<string | null> {
		try {
			const status = await callFor<PgpStatus>(account, "pgp.unlock", { passphrase, fingerprint });
			if (!account) this.status = status;
			return null;
		} catch (e) {
			return errorDetail(e) === "pgp-wrong-passphrase" ? t("pgp.wrongPassphrase") : errorText(e);
		}
	}

	async lock() {
		const status = await this.run(() => call<PgpStatus>("pgp.lock"), t("pgp.lockedAll"));
		if (status) this.status = status;
	}

	/** Opens the unlock dialog; true once unlocked. */
	askUnlock(account: string | null = null, fingerprint: string | null = null): Promise<boolean> {
		this.unlocking?.resolve(false);
		return new Promise((resolve) => (this.unlocking = { account, fingerprint, resolve }));
	}

	finishUnlock(ok: boolean) {
		const req = this.unlocking;
		this.unlocking = null;
		req?.resolve(ok);
	}

	async deleteSecret(fingerprint: string) {
		const status = await this.run(() => call<PgpStatus>("pgp.deleteSecret", { fingerprint }), t("pgp.deleted"));
		if (status) this.status = status;
	}

	async exportPublic(fingerprint: string) {
		const out = await this.run(() => call<{ filename: string; armored: string }>("pgp.exportPublic", { fingerprint }));
		if (out) await saveText(out.filename, out.armored, "application/pgp-keys");
	}

	async importPublic(armored: string): Promise<boolean> {
		const keys = await this.run(() => call<PgpPublicKey[]>("pgp.importPublic", { armored }));
		if (!keys) return false;
		toast.success(t("pgp.publicImported", { who: keys.map((k) => k.email).join(", ") }));
		await this.loadPublic();
		return true;
	}

	async importAttachment(m: Message, a: AttachmentInfo) {
		const keys = await this.run(() => callFor<PgpPublicKey[]>(m.account, "pgp.importAttachment", { folder: m.folder, uid: m.uid, part: a.part }));
		if (keys) toast.success(t("pgp.publicImported", { who: keys.map((k) => k.email).join(", ") }));
		if (!m.account) await this.loadPublic();
	}

	async deletePublic(email: string) {
		// The engine answers null, as `run` does on failure.
		if (await this.run(() => call("pgp.deletePublic", { email }).then(() => true))) await this.loadPublic();
	}

	/** Looks the key of `email` up on its domain (WKD, HTTPS). */
	async lookup(email: string): Promise<boolean> {
		const keys = await this.run(() => call<PgpPublicKey[]>("pgp.lookup", { email }));
		if (!keys) return false;
		toast.success(t("pgp.publicImported", { who: keys.map((k) => k.email).join(", ") }));
		await this.loadPublic();
		return true;
	}

	/** Whether the recipients can get the message encrypted, from `account`. */
	readiness(account: string | null, from: string, emails: string[]): Promise<PgpReadiness> {
		return callFor<PgpReadiness>(account, "pgp.recipients", { from, emails });
	}

	/** The account's public key as an attachment of the message being written. */
	attachPublicKey(account: string | null, email: string): Promise<Upload> {
		return callFor<Upload>(account, "pgp.attachPublicKey", { email });
	}
}

export const pgp = new PgpState();
