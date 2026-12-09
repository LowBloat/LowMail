//! Autocrypt Level 1 headers: the sender's key travels with every message
//! (`Autocrypt: addr=…; prefer-encrypt=mutual; keydata=…`).

use base64::Engine;

/// One parsed `Autocrypt` header.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Autocrypt {
    /// Lower case.
    pub addr: String,
    pub prefer_encrypt: bool,
    pub keydata: Vec<u8>,
}

/// Parses a header value. Unknown critical attributes (not starting with
/// `_`) make the whole header invalid, as the specification says.
pub fn parse(value: &str) -> Option<Autocrypt> {
    let mut addr = None;
    let mut prefer_encrypt = false;
    let mut keydata = None;
    for attr in value.split(';') {
        let attr = attr.trim();
        if attr.is_empty() {
            continue;
        }
        let (name, val) = attr.split_once('=')?;
        let name = name.trim().to_ascii_lowercase();
        let val = val.trim();
        match name.as_str() {
            "addr" => addr = Some(val.trim_matches(|c| c == '<' || c == '>').to_ascii_lowercase()),
            "prefer-encrypt" => prefer_encrypt = val.eq_ignore_ascii_case("mutual"),
            "keydata" => {
                let clean: String = val.chars().filter(|c| !c.is_whitespace()).collect();
                keydata = Some(base64::engine::general_purpose::STANDARD.decode(clean).ok()?);
            }
            n if n.starts_with('_') => {}
            _ => return None,
        }
    }
    let addr = addr.filter(|a| a.contains('@'))?;
    let keydata = keydata.filter(|k| !k.is_empty())?;
    Some(Autocrypt { addr, prefer_encrypt, keydata })
}

/// The one valid header naming `from`, among the message's `Autocrypt`
/// header values; none when there are several (the specification ignores
/// them all then).
pub fn pick(values: &[String], from: &str) -> Option<Autocrypt> {
    let valid: Vec<Autocrypt> = values.iter().filter_map(|v| parse(v)).collect();
    if valid.len() != 1 {
        return None;
    }
    valid.into_iter().next().filter(|a| a.addr.eq_ignore_ascii_case(from.trim()))
}

/// The complete header field, folded, with its line break.
pub fn header(addr: &str, prefer_encrypt: bool, keydata: &[u8]) -> String {
    let data = base64::engine::general_purpose::STANDARD.encode(keydata);
    let mut out = format!("Autocrypt: addr={}; ", addr.trim());
    if prefer_encrypt {
        out.push_str("prefer-encrypt=mutual; ");
    }
    out.push_str("keydata=");
    let bytes = data.as_bytes();
    for chunk in bytes.chunks(72) {
        out.push_str("\r\n ");
        out.push_str(std::str::from_utf8(chunk).unwrap_or_default());
    }
    out.push_str("\r\n");
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_and_writes() {
        let h = header("Alice@Example.org", true, b"\x99\x01\x02key bytes");
        assert!(h.starts_with("Autocrypt: addr=Alice@Example.org; prefer-encrypt=mutual; keydata=\r\n "));
        assert!(h.lines().all(|l| l.len() <= 78));
        let value = h.trim_start_matches("Autocrypt:").replace("\r\n", "");
        let a = parse(&value).unwrap();
        assert_eq!(a.addr, "alice@example.org");
        assert!(a.prefer_encrypt);
        assert_eq!(a.keydata, b"\x99\x01\x02key bytes");
        let plain = parse("addr=bob@example.org; keydata=AQID").unwrap();
        assert!(!plain.prefer_encrypt);
        assert_eq!(plain.keydata, vec![1, 2, 3]);
    }

    #[test]
    fn refuses_bad_headers() {
        // Unknown critical attribute, missing parts, bad base64.
        assert!(parse("addr=a@x.org; keydata=AQID; color=blue").is_none());
        assert!(parse("addr=a@x.org; keydata=AQID; _color=blue").is_some());
        assert!(parse("keydata=AQID").is_none());
        assert!(parse("addr=a@x.org").is_none());
        assert!(parse("addr=a@x.org; keydata=***").is_none());
        // Several headers, or one for another address: none taken.
        let one = "addr=a@x.org; keydata=AQID".to_string();
        let two = "addr=a@x.org; keydata=AQIE".to_string();
        assert!(pick(std::slice::from_ref(&one), "A@x.org").is_some());
        assert!(pick(&[one.clone(), two], "a@x.org").is_none());
        assert!(pick(&[one], "b@x.org").is_none());
    }
}
