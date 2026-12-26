package imap

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// header is a literal with a message header, in a transcript.
func header(subject string) string {
	lines := []string{"Subject: " + subject, "From: Ana <ana@x.org>", "Date: Sat, 6 May 2023 18:48:30 +0200", "", ""}
	return fmt.Sprintf("{%d}\nS: %s", len(strings.Join(lines, "\r\n")), strings.Join(lines, "\nS: "))
}

// TestServers signs in to the servers people use, lists the folders and
// reads the newest messages, each server in its own words.
func TestServers(t *testing.T) {
	fetch := listFetch
	cases := []struct {
		name, transcript, folders string
		selected                  Selected
		subjects                  []string
		files                     []bool
	}{
		{"Dovecot", `
			S: * OK [CAPABILITY IMAP4rev1 SASL-IR LOGIN-REFERRALS ID ENABLE IDLE LITERAL+ AUTH=PLAIN AUTH=LOGIN] Dovecot (Debian) ready.
			C: A0001 LOGIN "ana@x.org" "pw"
			S: * CAPABILITY IMAP4rev1 SASL-IR LOGIN-REFERRALS ID ENABLE IDLE SORT ESEARCH SPECIAL-USE LIST-EXTENDED LIST-STATUS LITERAL+
			S: A0001 OK Logged in
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4rev1 SASL-IR LOGIN-REFERRALS ID ENABLE IDLE SORT ESEARCH SPECIAL-USE LIST-EXTENDED LIST-STATUS LITERAL+
			S: A0002 OK Capability completed (0.001 + 0.000 secs).
			C: A0003 ID ("name" "LowMail" "version" "0")
			S: * ID ("name" "Dovecot")
			S: A0003 OK ID completed (0.001 + 0.000 secs).
			C: A0004 LIST "" "*" RETURN (SUBSCRIBED SPECIAL-USE)
			S: * LIST (\Subscribed \HasNoChildren \Sent) "." INBOX.Sent
			S: * LIST (\Subscribed \HasNoChildren) "." INBOX.Projetos
			S: * LIST (\Subscribed \HasChildren) "." INBOX
			S: A0004 OK List completed (0.001 + 0.000 secs).
			C: A0005 SELECT "INBOX"
			S: * FLAGS (\Answered \Flagged \Deleted \Seen \Draft $Forwarded)
			S: * OK [PERMANENTFLAGS (\Answered \Flagged \Deleted \Seen \Draft $Forwarded \*)] Flags permitted.
			S: * 2 EXISTS
			S: * 0 RECENT
			S: * OK [UNSEEN 2] First unseen.
			S: * OK [UIDVALIDITY 1530000000] UIDs valid
			S: * OK [UIDNEXT 10] Predicted next UID
			S: * OK [HIGHESTMODSEQ 41] Highest
			S: A0005 OK [READ-WRITE] Select completed (0.002 + 0.000 + 0.001 secs).
			C: A0006 UID SEARCH UNDELETED
			S: * SEARCH 7 9
			S: A0006 OK Search completed (0.001 + 0.000 secs).
			C: A0007 UID FETCH 7,9 ` + fetch + `
			S: * 1 FETCH (UID 7 FLAGS (\Seen) INTERNALDATE "06-May-2023 18:48:30 +0200" RFC822.SIZE 900 BODYSTRUCTURE ` + textPart + ` BODY[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)] ` + header("a") + `)
			S: * 2 FETCH (UID 9 FLAGS () INTERNALDATE "06-May-2023 18:48:30 +0200" RFC822.SIZE 900 BODYSTRUCTURE (` + textPart + pdfPart + ` "mixed" ("boundary" "x") NIL NIL NIL) BODY[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)] ` + header("b") + `)
			S: A0007 OK Fetch completed (0.001 + 0.000 secs).
		`, "INBOX [inbox] *\nSent [sent] *\nProjetos *\n",
			Selected{Path: "INBOX", UIDValidity: 1530000000, Exists: 2, UIDNext: 10, NewKeywords: true}, []string{"b", "a"}, []bool{true, false}},

		{"Cyrus", `
			S: * OK [CAPABILITY IMAP4rev1 LITERAL+ ID ENABLE AUTH=PLAIN SASL-IR] mail.x.org Cyrus IMAP 3.6.1 server ready
			C: A0001 LOGIN "ana@x.org" "pw"
			S: A0001 OK [CAPABILITY IMAP4rev1 LITERAL+ ENABLE ACL ANNOTATE-EXPERIMENT-1 LIST-EXTENDED SPECIAL-USE URLAUTH=BINARY] User logged in SESSIONID=<cyrus-1>
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4rev1 LITERAL+ ENABLE ACL ANNOTATE-EXPERIMENT-1 LIST-EXTENDED SPECIAL-USE URLAUTH=BINARY
			S: A0002 OK Completed
			C: A0003 LIST "" "*" RETURN (SUBSCRIBED SPECIAL-USE)
			S: * LIST (\HasChildren \Subscribed) "/" INBOX
			S: * LIST (\HasNoChildren \Subscribed \Drafts) "/" Drafts
			S: * LIST (\NonExistent \HasChildren) "/" "Other Users"
			S: * LIST (\HasNoChildren) "/" "Other Users/bob"
			S: A0003 OK Completed (0.000 secs 5 calls)
			C: A0004 SELECT "INBOX"
			S: * 1 EXISTS
			S: * 0 RECENT
			S: * FLAGS (\Answered \Flagged \Draft \Deleted \Seen)
			S: * OK [PERMANENTFLAGS (\Answered \Flagged \Draft \Deleted \Seen \*)] Ok
			S: * OK [UIDVALIDITY 1683391710] Ok
			S: * OK [UIDNEXT 4] Ok
			S: * OK [HIGHESTMODSEQ 88] Ok
			S: * OK [URLMECH INTERNAL] Ok
			S: * OK [ANNOTATIONS 65536] Ok
			S: A0004 OK [READ-WRITE] Completed
			C: A0005 UID SEARCH UNDELETED
			S: * SEARCH 3
			S: A0005 OK Completed (1 msgs in 0.000 secs)
			C: A0006 UID FETCH 3 ` + fetch + `
			S: * 1 FETCH (FLAGS (\Recent) UID 3 INTERNALDATE " 6-May-2023 18:48:30 +0200" RFC822.SIZE 900 BODYSTRUCTURE (("TEXT" "PLAIN" ("CHARSET" "UTF-8") NIL NIL "QUOTED-PRINTABLE" 40 2 NIL NIL NIL NIL)("TEXT" "HTML" ("CHARSET" "UTF-8") NIL NIL "QUOTED-PRINTABLE" 90 3 NIL NIL NIL NIL) "ALTERNATIVE" ("BOUNDARY" "b1") NIL NIL NIL) BODY[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)] ` + header("c") + `)
			S: A0006 OK Completed (0.000 sec)
		`, "INBOX [inbox] *\nDrafts [drafts] *\nOther Users/bob\n",
			Selected{Path: "INBOX", UIDValidity: 1683391710, Exists: 1, UIDNext: 4, NewKeywords: true}, []string{"c"}, []bool{false}},

		{"Courier", `
			S: * OK [CAPABILITY IMAP4rev1 UIDPLUS CHILDREN NAMESPACE THREAD=ORDEREDSUBJECT THREAD=REFERENCES SORT QUOTA IDLE ACL ACL2=UNION] Courier-IMAP ready. Copyright 1998-2018 Double Precision, Inc.  See COPYING for distribution information.
			C: A0001 LOGIN "ana@x.org" "pw"
			S: A0001 OK LOGIN Ok.
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4rev1 UIDPLUS CHILDREN NAMESPACE THREAD=ORDEREDSUBJECT THREAD=REFERENCES SORT QUOTA IDLE ACL ACL2=UNION
			S: A0002 OK CAPABILITY completed
			C: A0003 LIST "" "*"
			S: * LIST (\Unmarked \HasChildren) "." "INBOX"
			S: * LIST (\HasNoChildren) "." "INBOX.Sent"
			S: * LIST (\HasNoChildren) "." "INBOX.Relat&APM-rios"
			S: A0003 OK LIST completed
			C: A0004 LSUB "" "*"
			S: * LSUB (\Unmarked \HasChildren) "." "INBOX"
			S: * LSUB (\HasNoChildren) "." "INBOX.Sent"
			S: A0004 OK LSUB completed
			C: A0005 SELECT "INBOX"
			S: * FLAGS ($Forwarded \Draft \Answered \Flagged \Deleted \Seen \Recent)
			S: * OK [PERMANENTFLAGS ($Forwarded \* \Draft \Answered \Flagged \Deleted \Seen)] Limited
			S: * 1 EXISTS
			S: * 0 RECENT
			S: * OK [UIDVALIDITY 1171376400] Ok
			S: * OK [MYRIGHTS "acdilrsw"] ACL
			S: A0005 OK [READ-WRITE] Ok
			C: A0006 UID SEARCH UNDELETED
			S: * SEARCH 12
			S: A0006 OK SEARCH done.
			C: A0007 UID FETCH 12 ` + fetch + `
			S: * 1 FETCH (UID 12 FLAGS (\Seen) INTERNALDATE "06-May-2023 18:48:30 +0200" RFC822.SIZE 900 BODYSTRUCTURE ("text" "plain" ("charset" "us-ascii") NIL NIL "7bit" 40 2 NIL NIL NIL) BODY[HEADER.FIELDS ("DATE" "FROM" "TO" "CC" "SUBJECT" "MESSAGE-ID" "IN-REPLY-TO" "REFERENCES" "X-PRIORITY" "IMPORTANCE" "PRIORITY" "LIST-UNSUBSCRIBE")] ` + header("d") + `)
			S: A0007 OK FETCH completed.
		`, "INBOX [inbox] *\nSent [sent] *\nRelatórios\n",
			Selected{Path: "INBOX", UIDValidity: 1171376400, Exists: 1, NewKeywords: true}, []string{"d"}, []bool{false}},

		{"Exchange", `
			S: * OK The Microsoft Exchange IMAP4 service is ready. [TQBOADIAUABSADAA]
			C: A0001 LOGIN "ana@x.org" "pw"
			S: A0001 OK LOGIN completed.
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4 IMAP4rev1 AUTH=PLAIN AUTH=XOAUTH2 SASL-IR UIDPLUS MOVE ID UNSELECT CHILDREN IDLE NAMESPACE LITERAL+
			S: A0002 OK CAPABILITY completed.
			C: A0003 ID ("name" "LowMail" "version" "0")
			S: * ID ("name" "Microsoft.Exchange.Imap4.Imap4Server" "version" "15.20")
			S: A0003 OK ID completed
			C: A0004 LIST "" "*"
			S: * LIST (\HasNoChildren) "/" Calendar
			S: * LIST (\HasNoChildren \Trash) "/" "Deleted Items"
			S: * LIST (\HasNoChildren) "/" "Sent Items"
			S: * LIST (\Marked \HasNoChildren) "/" INBOX
			S: A0004 OK LIST completed.
			C: A0005 LSUB "" "*"
			S: * LSUB (\HasNoChildren) "/" INBOX 
			S: A0005 OK LSUB completed.
			C: A0006 SELECT "INBOX"
			S: * 3 EXISTS
			S: * 0 RECENT
			S: * FLAGS (\Seen \Answered \Flagged \Deleted \Draft $MDNSent)
			S: * OK [PERMANENTFLAGS (\Seen \Answered \Flagged \Deleted \Draft $MDNSent)] Permanent flags
			S: * OK [UIDVALIDITY 14] UIDVALIDITY value
			S: * OK [UIDNEXT 31] The next unique identifier value
			S: A0006 OK [READ-WRITE] SELECT completed.
			C: A0007 UID SEARCH UNDELETED
			S: * SEARCH 25 28 30 
			S: A0007 OK SEARCH completed.
			C: A0008 UID FETCH 25,28,30 ` + fetch + `
			S: * 1 FETCH (BODY[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)] ` + header("e") + ` UID 25 FLAGS (\Seen) INTERNALDATE "06-May-2023 16:48:30 +0000" RFC822.SIZE 900 BODYSTRUCTURE (((("text" "plain" ("charset" "iso-8859-1") NIL NIL "quoted-printable" 40 2 NIL NIL NIL NIL)("text" "html" ("charset" "iso-8859-1") NIL NIL "quoted-printable" 90 3 NIL NIL NIL NIL) "alternative" ("boundary" "_001_") NIL NIL)("image" "png" ("name" "image001.png") "<image001.png@01>" "image001.png" "base64" 700 NIL ("inline" ("filename" "image001.png" "size" "500")) NIL NIL) "related" ("boundary" "_002_" "type" "multipart/alternative") NIL NIL)("application" "vnd.ms-excel" ("name" "a.xls") NIL "a.xls" "base64" 700 NIL ("attachment" ("filename" "a.xls")) NIL NIL) "mixed" ("boundary" "_003_") NIL "pt-BR"))
			S: * 3 FETCH (UID 30 FLAGS () RFC822.SIZE 900 BODYSTRUCTURE NIL BODY[HEADER.FIELDS (SUBJECT)] ` + header("f") + `)
			S: A0008 NO Some of the requested messages no longer exist.
		`, "INBOX [inbox] *\nSent Items [sent]\nDeleted Items [trash]\nCalendar\n",
			Selected{Path: "INBOX", UIDValidity: 14, Exists: 3, UIDNext: 31}, []string{"f", "e"}, []bool{false, true}},

		{"Gmail", `
			S: * OK Gimap ready for requests from 192.0.2.1 a1-2002abc
			C: A0001 LOGIN "ana@x.org" "pw"
			S: * CAPABILITY IMAP4rev1 UNSELECT IDLE NAMESPACE QUOTA ID XLIST CHILDREN X-GM-EXT-1 UIDPLUS COMPRESS=DEFLATE ENABLE MOVE CONDSTORE ESEARCH UTF8=ACCEPT LIST-EXTENDED LIST-STATUS LITERAL- SPECIAL-USE APPENDLIMIT=35651584
			S: A0001 OK ana@x.org authenticated (Success)
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4rev1 UNSELECT IDLE NAMESPACE QUOTA XLIST CHILDREN X-GM-EXT-1 UIDPLUS COMPRESS=DEFLATE ENABLE MOVE CONDSTORE ESEARCH UTF8=ACCEPT LIST-EXTENDED LIST-STATUS LITERAL- SPECIAL-USE APPENDLIMIT=35651584
			S: A0002 OK Success
			C: A0003 LIST "" "*" RETURN (SUBSCRIBED SPECIAL-USE)
			S: * LIST (\HasNoChildren \Subscribed) "/" "INBOX"
			S: * LIST (\HasChildren \NonExistent \Subscribed) "/" "[Gmail]"
			S: * LIST (\HasNoChildren \Subscribed \Trash) "/" "[Gmail]/Lixeira"
			S: A0003 OK Success
			C: A0004 SELECT "INBOX"
			S: * FLAGS (\Answered \Flagged \Draft \Deleted \Seen $NotPhishing $Phishing)
			S: * OK [PERMANENTFLAGS (\Answered \Flagged \Draft \Deleted \Seen $NotPhishing $Phishing \*)] Flags permitted.
			S: * OK [UIDVALIDITY 1] UIDs valid.
			S: * 1 EXISTS
			S: * 0 RECENT
			S: * OK [UIDNEXT 40] Predicted next UID.
			S: * OK [HIGHESTMODSEQ 1234567]
			S: A0004 OK [READ-WRITE] INBOX selected. (Success)
			C: A0005 UID SEARCH UNDELETED
			S: * SEARCH 39
			S: A0005 OK SEARCH completed (Success)
			C: A0006 UID FETCH 39 ` + fetch + `
			S: * 1 FETCH (UID 39 RFC822.SIZE 900 INTERNALDATE "06-May-2023 16:48:30 +0000" FLAGS ($NotPhishing \Seen) BODYSTRUCTURE ("TEXT" "HTML" ("CHARSET" "utf-8") NIL NIL "BASE64" 4000 52 NIL NIL NIL) BODY[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)] ` + header("g") + `)
			S: A0006 OK Success
		`, "INBOX [inbox] *\n[Gmail]/Lixeira [trash] *\n",
			Selected{Path: "INBOX", UIDValidity: 1, Exists: 1, UIDNext: 40, NewKeywords: true}, []string{"g"}, []bool{false}},

		{"Yahoo", `
			S: * OK [CAPABILITY IMAP4rev1 SASL-IR AUTH=PLAIN AUTH=XOAUTH2 AUTH=OAUTHBEARER ID MOVE NAMESPACE XYMHIGHESTMODSEQ UIDPLUS LITERAL+ CHILDREN UNSELECT X-MSG-EXT OBJECTID] IMAP4rev1 Hello
			C: A0001 LOGIN "ana@x.org" "pw"
			S: A0001 OK LOGIN completed
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4rev1 SASL-IR AUTH=PLAIN AUTH=XOAUTH2 MOVE NAMESPACE XYMHIGHESTMODSEQ UIDPLUS LITERAL+ CHILDREN UNSELECT X-MSG-EXT OBJECTID SPECIAL-USE LIST-EXTENDED
			S: A0002 OK CAPABILITY completed
			C: A0003 LIST "" "*" RETURN (SUBSCRIBED SPECIAL-USE)
			S: * LIST (\Junk \HasNoChildren \Subscribed) "/" "Bulk"
			S: * LIST (\HasNoChildren \Subscribed) "/" "Inbox"
			S: * LIST (\Archive \HasNoChildren) "/" "Archive"
			S: A0003 OK LIST completed
			C: A0004 SELECT "INBOX"
			S: * 1 EXISTS
			S: * 0 RECENT
			S: * OK [UIDVALIDITY 1] UIDs valid
			S: * OK [UIDNEXT 20] Predicted next UID
			S: * FLAGS (\Answered \Deleted \Draft \Flagged \Seen $Forwarded $Junk $NotJunk)
			S: * OK [PERMANENTFLAGS (\Answered \Deleted \Draft \Flagged \Seen $Forwarded $Junk $NotJunk)] Permanent flags
			S: * OK [HIGHESTMODSEQ 31]
			S: * OK [MAILBOXID (1)] Ok
			S: A0004 OK [READ-WRITE] SELECT completed; now in selected state
			C: A0005 UID SEARCH UNDELETED
			S: * SEARCH 19
			S: A0005 OK UID SEARCH completed
			C: A0006 UID FETCH 19 ` + fetch + `
			S: * 1 FETCH (UID 19 FLAGS (\Seen) INTERNALDATE "06-May-2023 16:48:30 +0000" RFC822.SIZE 900 BODYSTRUCTURE ("TEXT" "PLAIN" ("charset" "UTF-8") NIL NIL "7BIT" 40 2 NIL NIL NIL NIL) BODY[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)] ` + header("h") + `)
			S: A0006 OK UID FETCH completed
		`, "INBOX [inbox] *\nArchive [archive]\nBulk [junk] *\n",
			Selected{Path: "INBOX", UIDValidity: 1, Exists: 1, UIDNext: 20}, []string{"h"}, []bool{false}},

		{"iCloud", `
			S: * OK [CAPABILITY XAPPLEPUSHSERVICE IMAP4 IMAP4rev1 SASL-IR AUTH=ATOKEN AUTH=PLAIN AUTH=ATOKEN2 AUTH=XOAUTH2] (2123B7-1a2b3c) IMAP service ready
			C: A0001 LOGIN "ana@x.org" "pw"
			S: A0001 OK [CAPABILITY XAPPLEPUSHSERVICE IMAP4 IMAP4rev1 ACL QUOTA LITERAL+ NAMESPACE UIDPLUS CHILDREN BINARY UNSELECT SORT CATENATE URLAUTH LANGUAGE ESEARCH ESORT THREAD=ORDEREDSUBJECT THREAD=REFERENCES CONDSTORE ENABLE CONTEXT=SEARCH CONTEXT=SORT WITHIN SASL-IR SEARCHRES XSENDER X-NETSCAPE XSERVERINFO X-SUN-SORT ANNOTATE-EXPERIMENT-1 X-UNAUTHENTICATE X-SUN-IMAP X-ANNOTATEMORE XUM1 ID IDLE] User ana logged in
			C: A0002 CAPABILITY
			S: * CAPABILITY XAPPLEPUSHSERVICE IMAP4 IMAP4rev1 ACL QUOTA LITERAL+ NAMESPACE UIDPLUS CHILDREN BINARY UNSELECT SORT ESEARCH ESORT CONDSTORE ENABLE IDLE
			S: A0002 OK CAPABILITY completed
			C: A0003 LIST "" "*"
			S: * LIST (\Noinferiors) "/" "INBOX"
			S: * LIST (\HasNoChildren) "/" "Deleted Messages"
			S: * LIST (\HasNoChildren) "/" Junk
			S: * LIST (\HasNoChildren) "/" "Sent Messages"
			S: A0003 OK LIST completed (took 1 ms)
			C: A0004 LSUB "" "*"
			S: * LSUB (\Noinferiors) "/" "INBOX"
			S: A0004 OK LSUB completed (took 1 ms)
			C: A0005 SELECT "INBOX"
			S: * FLAGS (\Answered \Flagged \Draft \Deleted \Seen $NotJunk NotJunk)
			S: * OK [PERMANENTFLAGS (\Answered \Flagged \Draft \Deleted \Seen \*)]
			S: * 2 EXISTS
			S: * 0 RECENT
			S: * OK [UNSEEN 2]
			S: * OK [UIDVALIDITY 1451474060]
			S: * OK [UIDNEXT 60]
			S: * OK [HIGHESTMODSEQ 700]
			S: A0005 OK [READ-WRITE] SELECT completed (took 1 ms)
			C: A0006 UID SEARCH UNDELETED
			S: * SEARCH 59 58
			S: A0006 OK SEARCH completed (took 2 ms)
			C: A0007 UID FETCH 58:59 ` + fetch + `
			S: * 2 FETCH (UID 59 FLAGS ($NotJunk NotJunk) INTERNALDATE "06-May-2023 16:48:30 +0000" RFC822.SIZE 900 BODYSTRUCTURE (("text" "plain" ("CHARSET" "UTF-8") NIL NIL NIL 1694 51 NIL NIL NIL NIL)("text" "html" ("CHARSET" "UTF-8") NIL NIL "quoted-printable" 5750 77 NIL NIL NIL NIL) "alternative" ("BOUNDARY" "94eb") NIL NIL NIL) BODY[HEADER.FIELDS ("DATE" "FROM" "SUBJECT")] ` + header("i") + `)
			S: * 1 FETCH (UID 58 FLAGS (\Seen) INTERNALDATE "06-May-2023 16:48:30 +0000" RFC822.SIZE 900 BODYSTRUCTURE ("text" "plain" NIL NIL NIL NIL 5 1 NIL NIL NIL NIL) BODY[HEADER.FIELDS ("DATE" "FROM" "SUBJECT")] ` + header("j") + `)
			S: A0007 OK FETCH completed (took 5 ms)
		`, "INBOX [inbox] noinferiors *\nSent Messages [sent]\nJunk [junk]\nDeleted Messages [trash]\n",
			Selected{Path: "INBOX", UIDValidity: 1451474060, Exists: 2, UIDNext: 60, NewKeywords: true}, []string{"i", "j"}, []bool{false, false}},

		{"Zimbra", `
			S: * OK mail.x.org Zimbra 8.8.15_GA_4581 IMAP4rev1 server ready
			C: A0001 LOGIN "ana@x.org" "pw"
			S: A0001 OK [CAPABILITY IMAP4rev1 ACL BINARY CATENATE CHILDREN CONDSTORE ENABLE ESEARCH ESORT I18NLEVEL=1 ID IDLE LIST-EXTENDED LIST-STATUS LITERAL+ MULTIAPPEND NAMESPACE QRESYNC QUOTA RIGHTS=ektx SASL-IR SEARCHRES SORT THREAD=ORDEREDSUBJECT UIDPLUS UNSELECT WITHIN XLIST] LOGIN completed
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4rev1 ACL BINARY CATENATE CHILDREN CONDSTORE ENABLE ESEARCH ESORT IDLE LIST-EXTENDED LIST-STATUS LITERAL+ QRESYNC QUOTA SORT UIDPLUS UNSELECT
			S: A0002 OK CAPABILITY completed
			C: A0003 LIST "" "*"
			S: * LIST (\HasNoChildren) "/" "Chats"
			S: * LIST (\HasNoChildren) "/" "INBOX"
			S: * LIST (\NoInferiors) "/" "Trash"
			S: A0003 OK LIST completed
			C: A0004 LSUB "" "*"
			S: * LSUB () "/" "INBOX"
			S: * LSUB () "/" "Trash"
			S: A0004 OK LSUB completed
			C: A0005 SELECT "INBOX"
			S: * 1 EXISTS
			S: * 0 RECENT
			S: * OK [UNSEEN 1] mailbox contains unseen messages
			S: * OK [UIDVALIDITY 1] UIDs are valid for this mailbox
			S: * OK [UIDNEXT 300] next expected UID is 300
			S: * FLAGS (\Answered \Deleted \Draft \Flagged \Seen $Forwarded $MDNSent Forwarded Junk NonJunk NotJunk)
			S: * OK [PERMANENTFLAGS (\Answered \Deleted \Draft \Flagged \Seen $Forwarded $MDNSent Forwarded \*)] junk-related flags are not permanent
			S: * OK [HIGHESTMODSEQ 55] modseq tracked on this mailbox
			S: A0005 OK [READ-WRITE] SELECT completed
			C: A0006 UID SEARCH UNDELETED
			S: * SEARCH 299
			S: A0006 OK SEARCH completed
			C: A0007 UID FETCH 299 ` + fetch + `
			S: * 1 FETCH (UID 299 INTERNALDATE "06-May-2023 13:48:30 -0300" RFC822.SIZE 900 FLAGS (\Recent) BODY[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)] ` + header("k") + ` BODYSTRUCTURE (("TEXT" "PLAIN" ("CHARSET" "UTF-8") NIL NIL "7BIT" 40 2 NIL NIL NIL NIL)("MESSAGE" "RFC822" ("NAME" "x.eml") NIL NIL "7BIT" 500 ("Wed, 1 Jan 2020 10:00:00 +0000" "Assunto" ((NIL NIL "a" "b.c")) ((NIL NIL "a" "b.c")) ((NIL NIL "a" "b.c")) NIL NIL NIL NIL "<x@y>") ("TEXT" "PLAIN" NIL NIL NIL "7BIT" 10 1 NIL NIL NIL NIL) 12 NIL ("ATTACHMENT" ("FILENAME" "x.eml")) NIL NIL) "MIXED" ("BOUNDARY" "z") NIL NIL NIL))
			S: A0007 OK FETCH completed
		`, "INBOX [inbox] *\nTrash [trash] noinferiors *\nChats\n",
			Selected{Path: "INBOX", UIDValidity: 1, Exists: 1, UIDNext: 300, NewKeywords: true}, []string{"k"}, []bool{true}},

		{"hMailServer", `
			S: * OK IMAPrev1
			C: A0001 LOGIN "ana@x.org" "pw"
			S: A0001 OK LOGIN completed
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4 IMAP4rev1 CHILDREN IDLE QUOTA SORT ACL NAMESPACE RIGHTS=texk
			S: A0002 OK CAPABILITY completed
			C: A0003 LIST "" "*"
			S: * LIST (\HasNoChildren) "." "INBOX"
			S: * LIST (\HasNoChildren) "." "Itens Enviados"
			S: A0003 OK LIST completed
			C: A0004 LSUB "" "*"
			S: * LSUB (\HasNoChildren) "." "INBOX"
			S: A0004 OK LSUB completed
			C: A0005 SELECT "INBOX"
			S: * 1 EXISTS
			S: * 1 RECENT
			S: * FLAGS (\Deleted \Seen \Draft \Answered \Flagged)
			S: * OK [UIDVALIDITY 1600000000] current uidvalidity
			S: * OK [UNSEEN 1] unseen messages
			S: * OK [UIDNEXT 6] next uid
			S: * OK [PERMANENTFLAGS (\Deleted \Seen \Draft \Answered \Flagged)] limited
			S: A0005 OK [READ-WRITE] SELECT completed
			C: A0006 UID SEARCH UNDELETED
			S: * SEARCH 5
			S: A0006 OK Search completed
			C: A0007 UID FETCH 5 ` + fetch + `
			S: * 1 FETCH (UID 5 FLAGS () INTERNALDATE "06-May-2023 13:48:30 -0300" RFC822.SIZE 900 BODYSTRUCTURE ("TEXT" "PLAIN" ("CHARSET" "utf-8") NIL NIL "8bit" 40 2 NIL NIL NIL) BODY[HEADER.FIELDS (DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE)] ` + header("l") + `)
			S: A0007 OK FETCH completed
		`, "INBOX [inbox] *\nItens Enviados [sent]\n",
			Selected{Path: "INBOX", UIDValidity: 1600000000, Exists: 1, UIDNext: 6}, []string{"l"}, []bool{false}},
	}
	for _, s := range cases {
		t.Run(s.name, func(t *testing.T) {
			ctx := t.Context()
			account := serve(t, transcript(t, s.transcript))
			account.Username = "ana@x.org"
			c, err := Open(ctx, account, oauth.WithPassword("pw"))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			list, err := c.ListFolders(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := outline(list.Folders); got != s.folders {
				t.Errorf("folders\n%s\nwant\n%s", got, s.folders)
			}
			if got, err := c.Select(ctx, "INBOX"); err != nil || got != s.selected {
				t.Errorf("selected %+v, %v", got, err)
			}
			uids, err := c.NewestUIDs(ctx, &model.Filter{}, 10)
			if err != nil {
				t.Fatal(err)
			}
			messages, err := c.FetchSummaries(ctx, "INBOX", uids)
			if err != nil {
				t.Fatal(err)
			}
			var subjects []string
			var files []bool
			for _, m := range messages {
				subjects, files = append(subjects, m.Subject), append(files, m.HasAttachments)
				if m.Date != 1683391710000 || m.Size != 900 || len(m.From) != 1 {
					t.Errorf("%+v", m)
				}
			}
			if !slices.Equal(subjects, s.subjects) || !slices.Equal(files, s.files) {
				t.Errorf("messages %q, files %v", subjects, files)
			}
		})
	}
}
