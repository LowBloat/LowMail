//! Labels: IMAP keywords with a display name and a colour.
//!
//! The keyword (an IMAP atom such as `$label_work`) is made from the name
//! once, when the label is created, and never changes: renaming or
//! recolouring a label only touches its definition in the store, never the
//! messages. Definitions live next to the settings (`kv` key `labels`).

use crate::error::{Error, Result};
use crate::model::{LABEL_COLORS, Label};

/// Prefix of the keywords LowMail makes for labels.
pub const PREFIX: &str = "$label_";
/// Longest keyword (other clients and servers cope with far more, but a
/// short one keeps STORE and SEARCH lines small).
const MAX_KEYWORD: usize = 48;
/// Longest label name, in characters.
pub const MAX_NAME: usize = 60;
/// Most labels per account.
pub const MAX_LABELS: usize = 100;

/// Whether `k` can be sent as a keyword in STORE and SEARCH: an IMAP atom
/// (RFC 3501 `flag-keyword`), never a system flag.
pub fn valid_keyword(k: &str) -> bool {
    !k.is_empty() && k.len() <= 128 && k.bytes().all(|b| (0x21..0x7f).contains(&b) && !b"(){%*\"\\]".contains(&b))
}

/// Lower case ASCII without accents, other characters as `_`.
fn slug(name: &str) -> String {
    let mut out = String::new();
    for c in name.chars().flat_map(char::to_lowercase) {
        let c = match c {
            'á' | 'à' | 'â' | 'ã' | 'ä' | 'å' => 'a',
            'é' | 'è' | 'ê' | 'ë' => 'e',
            'í' | 'ì' | 'î' | 'ï' => 'i',
            'ó' | 'ò' | 'ô' | 'õ' | 'ö' => 'o',
            'ú' | 'ù' | 'û' | 'ü' => 'u',
            'ç' => 'c',
            'ñ' => 'n',
            c if c.is_ascii_alphanumeric() => c,
            _ => '_',
        };
        if c == '_' && (out.is_empty() || out.ends_with('_')) {
            continue;
        }
        out.push(c);
    }
    let trimmed = out.trim_end_matches('_');
    trimmed.chars().take(MAX_KEYWORD - PREFIX.len() - 4).collect::<String>().trim_end_matches('_').to_string()
}

/// A keyword for a new label called `name`, unlike the ones `taken`
/// (compared without case, as IMAP does).
pub fn keyword_for(name: &str, taken: &[&str]) -> String {
    let base = match slug(name) {
        s if s.is_empty() => format!("{PREFIX}{}", &uuid::Uuid::new_v4().simple().to_string()[..8]),
        s => format!("{PREFIX}{s}"),
    };
    let free = |k: &str| !taken.iter().any(|t| t.eq_ignore_ascii_case(k));
    if free(&base) {
        return base;
    }
    (2..).map(|n| format!("{base}_{n}")).find(|k| free(k)).expect("an unused suffix")
}

/// Checks a label from the interface and gives it a keyword when it is new.
/// `existing` are the account's labels.
pub fn prepare(mut label: Label, existing: &[Label]) -> Result<Label> {
    label.name = label.name.trim().to_string();
    if label.name.is_empty() {
        return Err(Error::invalid("Give the label a name."));
    }
    if label.name.chars().count() > MAX_NAME {
        return Err(Error::invalid("The name is too long."));
    }
    if label.color.is_empty() {
        label.color = LABEL_COLORS[0].to_string();
    }
    if !LABEL_COLORS.contains(&label.color.as_str()) {
        return Err(Error::invalid("Unknown colour."));
    }
    let lower = label.name.to_lowercase();
    if existing.iter().any(|l| l.id != label.id && l.name.to_lowercase() == lower) {
        return Err(Error::invalid("A label with this name already exists."));
    }
    match existing.iter().find(|l| !label.id.is_empty() && l.id == label.id) {
        // The keyword stays what it was: renaming never touches messages.
        Some(old) => label.keyword = old.keyword.clone(),
        None => {
            if existing.len() >= MAX_LABELS {
                return Err(Error::invalid(format!("Keep at most {MAX_LABELS} labels.")));
            }
            let taken: Vec<&str> = existing.iter().map(|l| l.keyword.as_str()).collect();
            label.id = uuid::Uuid::new_v4().to_string();
            label.keyword = keyword_for(&label.name, &taken);
        }
    }
    Ok(label)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn keywords_are_safe_atoms() {
        assert_eq!(keyword_for("Trabalho", &[]), "$label_trabalho");
        assert_eq!(keyword_for("  Ação Urgente!! ", &[]), "$label_acao_urgente");
        assert_eq!(keyword_for("a (b) {c} %d* \"e\" \\f ]g", &[]), "$label_a_b_c_d_e_f_g");
        assert_eq!(keyword_for("Trabalho", &["$LABEL_trabalho", "$label_trabalho_2"]), "$label_trabalho_3");
        let emoji = keyword_for("🔥🔥", &[]);
        assert!(emoji.starts_with(PREFIX) && emoji.len() == PREFIX.len() + 8, "{emoji}");
        let long = keyword_for(&"x".repeat(200), &[]);
        assert!(long.len() <= MAX_KEYWORD);
        for k in ["$label_trabalho", &emoji, &long] {
            assert!(valid_keyword(k), "{k}");
        }
        for bad in ["", "\\Seen", "a b", "a(b", "a]b", "a*", "a%", "a\"b", "a{1}", "é"] {
            assert!(!valid_keyword(bad), "{bad}");
        }
    }

    #[test]
    fn prepare_keeps_the_keyword_on_rename() {
        let new = |name: &str| Label { id: String::new(), name: name.into(), keyword: "ignored".into(), color: "ocean".into() };
        let work = prepare(new(" Work "), &[]).unwrap();
        assert_eq!((work.name.as_str(), work.keyword.as_str(), work.color.as_str()), ("Work", "$label_work", "ocean"));
        assert!(!work.id.is_empty());
        let all = vec![work.clone()];
        assert!(prepare(new("work"), &all).is_err(), "names are unique without case");
        assert!(prepare(new(""), &all).is_err());
        assert!(prepare(Label { color: "pink".into(), ..new("X") }, &all).is_err());
        let renamed = prepare(Label { name: "Job".into(), keyword: "$evil(".into(), color: "rose".into(), ..work.clone() }, &all).unwrap();
        assert_eq!((renamed.id, renamed.keyword.as_str(), renamed.color.as_str()), (work.id, "$label_work", "rose"));
        let default_colour = prepare(Label { color: String::new(), ..new("Casa") }, &all).unwrap();
        assert_eq!(default_colour.color, LABEL_COLORS[0]);
    }
}
