//! LowMail engine: everything that talks to mail servers or keeps local
//! data, shared by the desktop app and the web server.

pub mod ai;
pub mod cache;
pub mod calendar;
pub mod compose;
pub mod dav;
pub mod discover;
pub mod error;
pub mod followup;
pub mod imap;
pub mod invites;
pub mod labels;
pub mod mime;
pub mod model;
pub mod net;
pub mod oauth;
pub mod outbox;
pub mod pgp;
pub mod rpc;
pub mod sanitize;
pub mod scheduled;
pub mod screener;
pub mod service;
pub mod sieve;
pub mod smtp;
pub mod store;
pub mod threads;
pub mod trust;
pub mod unsubscribe;
pub mod utf7;
pub mod vcard;

pub use error::{Error, ErrorKind, Result};
