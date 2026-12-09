//! IMAP4rev1 server (RFC 3501) with the extensions LowMail relies on.

pub(crate) mod fetch;
pub(crate) mod parser;
mod search;
mod session;
mod sort;
mod thread;
mod wire;

use std::sync::Arc;

use tokio::net::TcpStream;

use crate::store::Store;

/// Advertised in the greeting and in CAPABILITY responses.
pub(crate) const CAPABILITIES: &str = "IMAP4rev1 LITERAL+ SASL-IR AUTH=PLAIN AUTH=XOAUTH2 AUTH=OAUTHBEARER IDLE UIDPLUS MOVE \
     SPECIAL-USE SORT THREAD=REFERENCES QUOTA ID NAMESPACE UNSELECT CHILDREN";

/// The capabilities a connection announces: [`CAPABILITIES`], plus
/// CONDSTORE and QRESYNC (RFC 7162) with ENABLE (RFC 5161) when offered.
pub(crate) fn capabilities(condstore: bool) -> String {
    if condstore { format!("{CAPABILITIES} ENABLE CONDSTORE QRESYNC") } else { CAPABILITIES.to_string() }
}

/// Serves one IMAP connection until logout or disconnect.
pub(crate) async fn handle(stream: TcpStream, store: Arc<Store>) {
    session::Connection::new(stream, store).run().await;
}
