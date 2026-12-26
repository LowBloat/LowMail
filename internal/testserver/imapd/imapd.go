// Package imapd is the IMAP4rev1 server (RFC 3501) of the test server, with
// the extensions LowMail relies on.
package imapd

import (
	"context"
	"net"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
)

// baseCapabilities are in the greeting and in the answer to CAPABILITY.
const baseCapabilities = "IMAP4rev1 LITERAL+ SASL-IR AUTH=PLAIN AUTH=XOAUTH2 AUTH=OAUTHBEARER IDLE UIDPLUS MOVE " +
	"SPECIAL-USE SORT THREAD=REFERENCES QUOTA ID NAMESPACE UNSELECT CHILDREN"

// capabilities is what a connection announces. CONDSTORE and QRESYNC (RFC
// 7162) come with ENABLE (RFC 5161), which nothing else needs.
func capabilities(condstore bool) string {
	if condstore {
		return baseCapabilities + " ENABLE CONDSTORE QRESYNC"
	}
	return baseCapabilities
}

// Handle serves one connection until the client logs out or either side
// closes it. The caller closes conn, before Handle returns when the server
// hangs up (ctx ends at the same time) and else after it.
func Handle(_ context.Context, conn net.Conn, store *mailstore.Store) {
	newSession(conn, store).run()
}
