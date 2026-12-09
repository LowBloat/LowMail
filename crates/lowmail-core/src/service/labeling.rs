//! Labels: IMAP keywords on messages (`$label_work`), their names and
//! colours kept with the settings (`labels.rs`, the store).

use super::MailClient;
use crate::error::{Error, ErrorKind, Result};
use crate::labels;
use crate::model::*;

impl MailClient {
    /// Whether the server keeps new keywords: `\*` in the inbox's
    /// PERMANENTFLAGS.
    async fn keywords_allowed(&self) -> Result<bool> {
        let sel = with_conn!(self.pool, true, |conn| conn.select("INBOX").await)?;
        Ok(sel.new_keywords)
    }

    pub async fn labels(&self) -> Result<LabelState> {
        let labels = self.store.labels(&self.owner)?;
        let can_create = self.keywords_allowed().await?;
        Ok(LabelState { labels, can_create })
    }

    /// Creates a label, or renames or recolours one (its keyword stays, so
    /// no message changes).
    pub async fn save_label(&self, label: Label) -> Result<Label> {
        let known = self.store.labels(&self.owner)?.iter().any(|l| !label.id.is_empty() && l.id == label.id);
        if !known && !self.keywords_allowed().await? {
            return Err(Error::new(
                ErrorKind::Unsupported,
                "This server does not keep new keywords on messages, so labels cannot be created.",
            ));
        }
        self.store.save_label(&self.owner, label)
    }

    /// Deletes a label and takes its keyword off the messages of every
    /// folder (as far as the server allows; the definition goes anyway).
    pub async fn delete_label(&self, id: &str) -> Result<()> {
        let Some(label) = self.store.delete_label(&self.owner, id)? else {
            return Ok(());
        };
        if !labels::valid_keyword(&label.keyword) {
            return Ok(());
        }
        let filter = Filter { query: Some(Query::Keyword { value: label.keyword.clone() }), ..Filter::default() };
        let folders: Vec<Folder> = self.folders(false).await?.into_iter().filter(|f| f.selectable).collect();
        for f in folders {
            let (path, keyword) = (f.path.clone(), label.keyword.clone());
            let purged = with_conn!(self.pool, true, |conn| {
                let sel = conn.select(&path).await?;
                if sel.exists == 0 {
                    return Ok(false);
                }
                let uids = conn.sorted_uids(&Sort::default(), &filter).await?;
                if uids.is_empty() {
                    return Ok(false);
                }
                conn.store_flags(&uids, &[], &[keyword.as_str()]).await?;
                Ok(true)
            });
            match purged {
                Ok(true) => self.emit(MailEvent::FolderChanged { folder: f.path.clone() }),
                Ok(false) => {}
                Err(e) if e.is_connection_error() => return Err(e),
                Err(e) => tracing::warn!("label not removed in {}: {}", f.path, e.message),
            }
        }
        Ok(())
    }

    /// Adds and removes labels (by keyword) on messages of `folder`. Only
    /// keywords of defined labels are added; any well-formed one can go.
    pub async fn set_labels(&self, folder: &str, uids: &[u32], add: &[String], remove: &[String]) -> Result<()> {
        let defined = self.store.labels(&self.owner)?;
        if let Some(bad) = add.iter().find(|k| !defined.iter().any(|l| &l.keyword == *k)) {
            return Err(Error::invalid(format!("Unknown label: {bad}")));
        }
        if let Some(bad) = remove.iter().find(|k| !labels::valid_keyword(k)) {
            return Err(Error::invalid(format!("Not a keyword: {bad}")));
        }
        if uids.is_empty() || (add.is_empty() && remove.is_empty()) {
            return Ok(());
        }
        let add: Vec<&str> = add.iter().map(String::as_str).collect();
        let remove: Vec<&str> = remove.iter().map(String::as_str).collect();
        with_conn!(self.pool, true, |conn| {
            // A server without `\*` may still take keywords it already knows;
            // it answers NO otherwise.
            conn.select(folder).await?;
            conn.store_flags(uids, &add, &remove).await
        })
    }
}
