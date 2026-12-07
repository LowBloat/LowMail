//! OpenPGP keys (`pgp/`): the account's secret keys, kept only as OpenPGP
//! exports them protected by their passphrase, and the public keys of
//! correspondents, one per address.

use rusqlite::{OptionalExtension, params};

use super::Store;
use crate::error::Result;

pub(super) const SCHEMA: &str = r#"
CREATE TABLE IF NOT EXISTS pgp_secret (
    owner TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    email TEXT NOT NULL,
    user_id TEXT NOT NULL,
    added_at INTEGER NOT NULL,
    armored TEXT NOT NULL,
    PRIMARY KEY (owner, fingerprint)
);
CREATE TABLE IF NOT EXISTS pgp_public (
    owner TEXT NOT NULL,
    email TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    key_ids TEXT NOT NULL,
    user_id TEXT NOT NULL,
    source TEXT NOT NULL,
    prefer_encrypt INTEGER NOT NULL DEFAULT 0,
    seen_at INTEGER NOT NULL,
    armored TEXT NOT NULL,
    PRIMARY KEY (owner, email)
);
"#;

/// One of the account's secret keys. `armored` is passphrase-protected.
#[derive(Clone)]
pub struct SecretKeyRecord {
    pub fingerprint: String,
    /// The address the key is bound to (lower case).
    pub email: String,
    pub user_id: String,
    pub added_at: i64,
    pub armored: String,
}

impl std::fmt::Debug for SecretKeyRecord {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("SecretKeyRecord").field("fingerprint", &self.fingerprint).field("email", &self.email).finish_non_exhaustive()
    }
}

/// A correspondent's public key for one address.
#[derive(Debug, Clone)]
pub struct PublicKeyRecord {
    /// Lower case.
    pub email: String,
    pub fingerprint: String,
    /// Key ids of the key and its subkeys, upper-case hex.
    pub key_ids: Vec<String>,
    pub user_id: String,
    /// `import`, `attachment`, `wkd` or `autocrypt`.
    pub source: String,
    /// Autocrypt `prefer-encrypt=mutual`.
    pub prefer_encrypt: bool,
    /// Autocrypt: the date of the newest message that carried the key;
    /// otherwise when it was added. Milliseconds.
    pub seen_at: i64,
    pub armored: String,
}

fn public_row(r: &rusqlite::Row<'_>) -> rusqlite::Result<PublicKeyRecord> {
    Ok(PublicKeyRecord {
        email: r.get(0)?,
        fingerprint: r.get(1)?,
        key_ids: r.get::<_, String>(2)?.split_whitespace().map(str::to_string).collect(),
        user_id: r.get(3)?,
        source: r.get(4)?,
        prefer_encrypt: r.get(5)?,
        seen_at: r.get(6)?,
        armored: r.get(7)?,
    })
}

const PUBLIC_COLUMNS: &str = "email, fingerprint, key_ids, user_id, source, prefer_encrypt, seen_at, armored";

impl Store {
    pub fn pgp_secrets(&self, owner: &str) -> Result<Vec<SecretKeyRecord>> {
        let db = self.db.lock();
        let mut stmt = db.prepare(
            "SELECT fingerprint, email, user_id, added_at, armored FROM pgp_secret WHERE owner = ?1 ORDER BY added_at, fingerprint",
        )?;
        let rows = stmt.query_map(params![owner], |r| {
            Ok(SecretKeyRecord { fingerprint: r.get(0)?, email: r.get(1)?, user_id: r.get(2)?, added_at: r.get(3)?, armored: r.get(4)? })
        })?;
        Ok(rows.collect::<rusqlite::Result<Vec<_>>>()?)
    }

    pub fn save_pgp_secret(&self, owner: &str, record: &SecretKeyRecord) -> Result<()> {
        self.db.lock().execute(
            "INSERT INTO pgp_secret (owner, fingerprint, email, user_id, added_at, armored) VALUES (?1, ?2, ?3, ?4, ?5, ?6)
             ON CONFLICT (owner, fingerprint) DO UPDATE SET email = excluded.email, user_id = excluded.user_id, armored = excluded.armored",
            params![owner, record.fingerprint, record.email, record.user_id, record.added_at, record.armored],
        )?;
        Ok(())
    }

    pub fn delete_pgp_secret(&self, owner: &str, fingerprint: &str) -> Result<bool> {
        let n = self.db.lock().execute("DELETE FROM pgp_secret WHERE owner = ?1 AND fingerprint = ?2", params![owner, fingerprint])?;
        Ok(n > 0)
    }

    pub fn pgp_publics(&self, owner: &str) -> Result<Vec<PublicKeyRecord>> {
        let db = self.db.lock();
        let mut stmt = db.prepare(&format!("SELECT {PUBLIC_COLUMNS} FROM pgp_public WHERE owner = ?1 ORDER BY email"))?;
        let rows = stmt.query_map(params![owner], public_row)?;
        Ok(rows.collect::<rusqlite::Result<Vec<_>>>()?)
    }

    pub fn pgp_public(&self, owner: &str, email: &str) -> Result<Option<PublicKeyRecord>> {
        let db = self.db.lock();
        Ok(db
            .query_row(
                &format!("SELECT {PUBLIC_COLUMNS} FROM pgp_public WHERE owner = ?1 AND email = ?2"),
                params![owner, email.trim().to_ascii_lowercase()],
                public_row,
            )
            .optional()?)
    }

    pub fn save_pgp_public(&self, owner: &str, record: &PublicKeyRecord) -> Result<()> {
        self.db.lock().execute(
            "INSERT INTO pgp_public (owner, email, fingerprint, key_ids, user_id, source, prefer_encrypt, seen_at, armored)
             VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)
             ON CONFLICT (owner, email) DO UPDATE SET fingerprint = excluded.fingerprint, key_ids = excluded.key_ids,
               user_id = excluded.user_id, source = excluded.source, prefer_encrypt = excluded.prefer_encrypt,
               seen_at = excluded.seen_at, armored = excluded.armored",
            params![
                owner,
                record.email.to_ascii_lowercase(),
                record.fingerprint,
                record.key_ids.join(" "),
                record.user_id,
                record.source,
                record.prefer_encrypt,
                record.seen_at,
                record.armored
            ],
        )?;
        Ok(())
    }

    pub fn delete_pgp_public(&self, owner: &str, email: &str) -> Result<bool> {
        let n = self
            .db
            .lock()
            .execute("DELETE FROM pgp_public WHERE owner = ?1 AND email = ?2", params![owner, email.trim().to_ascii_lowercase()])?;
        Ok(n > 0)
    }
}
