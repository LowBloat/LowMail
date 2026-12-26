package seed

// Time zones as calendar programs send them along.
const (
	saoPaulo = `BEGIN:VTIMEZONE
TZID:America/Sao_Paulo
BEGIN:STANDARD
TZOFFSETFROM:-0300
TZOFFSETTO:-0300
TZNAME:-03
DTSTART:19700101T000000
END:STANDARD
END:VTIMEZONE
`
	newYork = `BEGIN:VTIMEZONE
TZID:America/New_York
BEGIN:DAYLIGHT
TZOFFSETFROM:-0500
TZOFFSETTO:-0400
TZNAME:EDT
DTSTART:19700308T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=2SU
END:DAYLIGHT
BEGIN:STANDARD
TZOFFSETFROM:-0400
TZOFFSETTO:-0500
TZNAME:EST
DTSTART:19701101T020000
RRULE:FREQ=YEARLY;BYMONTH=11;BYDAY=1SU
END:STANDARD
END:VTIMEZONE
`
)

// calendar is an iCalendar object of a method (iMIP, RFC 6047). The content
// has \n line breaks.
func calendar(method, content string) string {
	return crlf("BEGIN:VCALENDAR\nPRODID:-//LowMail demo//EN\nVERSION:2.0\nCALSCALE:GREGORIAN\nMETHOD:" + method + "\n" + content + "END:VCALENDAR\n")
}

func calendarPart(method, ics string) string {
	return "Content-Type: text/calendar; charset=utf-8; method=" + method + "\r\nContent-Transfer-Encoding: 8bit\r\n\r\n" + ics
}

// invitations are mails about events of the next days.
func (o owner) invitations() []message {
	day := func(days int) string { return o.now.AddDate(0, 0, days).Format("20060102") }
	stamp := o.now.UTC().Format("20060102T150405Z")

	request := calendar("REQUEST", saoPaulo+`BEGIN:VEVENT
UID:roadmap-q1.seed@acme.com.br
SEQUENCE:0
DTSTAMP:`+stamp+`
DTSTART;TZID=America/Sao_Paulo:`+day(3)+`T140000
DTEND;TZID=America/Sao_Paulo:`+day(3)+`T150000
SUMMARY:Revisão do roadmap Q1
LOCATION:Sala Atlas\, 3º andar
DESCRIPTION:Pauta:\n- prioridades do Q1\n- riscos
ORGANIZER;CN=Mariana Costa:mailto:mariana.costa@acme.com.br
ATTENDEE;CN=Mariana Costa;ROLE=CHAIR;PARTSTAT=ACCEPTED:mailto:mariana.costa@acme.com.br
ATTENDEE;CN=`+o.name+`;ROLE=REQ-PARTICIPANT;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:`+o.email+`
ATTENDEE;CN=Pedro Almeida;ROLE=OPT-PARTICIPANT;PARTSTAT=TENTATIVE:mailto:pedro.almeida@acme.com.br
STATUS:CONFIRMED
END:VEVENT
`)
	cancellation := calendar("CANCEL", `BEGIN:VEVENT
UID:fornecedores.seed@acme.com.br
SEQUENCE:1
DTSTAMP:`+stamp+`
DTSTART:`+day(5)+`T150000Z
DTEND:`+day(5)+`T163000Z
SUMMARY:Almoço com fornecedores
ORGANIZER;CN=Pedro Almeida:mailto:pedro.almeida@acme.com.br
ATTENDEE;CN=`+o.name+`;PARTSTAT=ACCEPTED:mailto:`+o.email+`
STATUS:CANCELLED
END:VEVENT
`)
	// An answer to an invitation of the user's own.
	reply := calendar("REPLY", `BEGIN:VEVENT
UID:partnership-kickoff.seed@lowmail.test
SEQUENCE:0
DTSTAMP:`+stamp+`
DTSTART:`+day(6)+`T180000Z
DTEND:`+day(6)+`T190000Z
SUMMARY:Partnership kickoff
ORGANIZER;CN=`+o.name+`:mailto:`+o.email+`
ATTENDEE;CN=Sarah Johnson;PARTSTAT=ACCEPTED:mailto:sarah@northwind.example
END:VEVENT
`)
	allDay := calendar("PUBLISH", `BEGIN:VEVENT
UID:recesso.seed@acme.com.br
DTSTAMP:`+stamp+`
DTSTART;VALUE=DATE:`+day(20)+`
DTEND;VALUE=DATE:`+day(22)+`
SUMMARY:Recesso de fim de ano
TRANSP:TRANSPARENT
END:VEVENT
`)
	recurring := calendar("REQUEST", saoPaulo+`BEGIN:VEVENT
UID:daily.seed@acme.com.br
SEQUENCE:0
DTSTAMP:`+stamp+`
DTSTART;TZID=America/Sao_Paulo:`+day(2)+`T093000
DURATION:PT15M
RRULE:FREQ=WEEKLY;BYDAY=MO,WE,FR;COUNT=24
SUMMARY:Daily do time
LOCATION:https://meet.acme.example/daily
ORGANIZER;CN=Gabriel Lima:mailto:gabriel.lima@acme.com.br
ATTENDEE;CN=`+o.name+`;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:`+o.email+`
ATTENDEE;CN=Fernanda Dias;PARTSTAT=ACCEPTED:mailto:fernanda.dias@acme.com.br
END:VEVENT
`)
	otherZone := calendar("REQUEST", newYork+`BEGIN:VEVENT
UID:partner-sync.seed@fabrikam.example
SEQUENCE:1
DTSTAMP:`+stamp+`
DTSTART;TZID=America/New_York:`+day(8)+`T100000
DTEND;TZID=America/New_York:`+day(8)+`T110000
SUMMARY:Partner sync
LOCATION:Fabrikam HQ\, New York
ORGANIZER;CN=Emily Chen:mailto:emily.chen@fabrikam.example
ATTENDEE;CN=Emily Chen;PARTSTAT=ACCEPTED:mailto:emily.chen@fabrikam.example
ATTENDEE;CN=`+o.name+`;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:`+o.email+`
END:VEVENT
`)
	// To accept into a calendar on the CalDAV server.
	workshop := crlf(`BEGIN:VCALENDAR
PRODID:-//LowMail demo//EN
VERSION:2.0
METHOD:REQUEST
BEGIN:VEVENT
UID:workshop-agenda.seed@northwind.example
SEQUENCE:0
DTSTAMP:` + stamp + `
DTSTART:` + day(4) + `T170000Z
DTEND:` + day(4) + `T183000Z
SUMMARY:Workshop de integração
LOCATION:Northwind\, sala 5
ORGANIZER;CN=Sarah Johnson:mailto:sarah@northwind.example
ATTENDEE;CN=Sarah Johnson;PARTSTAT=ACCEPTED:mailto:sarah@northwind.example
ATTENDEE;CN=` + o.name + `;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:` + o.email + `
END:VEVENT
END:VCALENDAR
`)

	return []message{
		{
			days: 1, mins: 20, from: addr("Mariana Costa", "mariana.costa@acme.com.br"),
			id:      "invite-request.seed@lowmail.test",
			subject: "Convite: Revisão do roadmap Q1",
			body: multipart("alternative", "invite-request",
				textQP("Mariana Costa convidou você para Revisão do roadmap Q1.\nSala Atlas, 3º andar.\n"),
				calendarPart("REQUEST", request),
			),
		},
		{
			days: 1, mins: 80, from: addr("Pedro Almeida", "pedro.almeida@acme.com.br"),
			id:      "invite-cancel.seed@lowmail.test",
			subject: "Cancelado: Almoço com fornecedores",
			flags:   seen,
			body: multipart("alternative", "invite-cancel",
				textQP("Pedro Almeida cancelou Almoço com fornecedores.\n"),
				calendarPart("CANCEL", cancellation),
			),
		},
		{
			days: 2, mins: 40, from: addr("Sarah Johnson", "sarah@northwind.example"),
			id:      "invite-reply.seed@lowmail.test",
			subject: "Accepted: Partnership kickoff",
			flags:   seen,
			body: multipart("alternative", "invite-reply",
				text8Bit("Sarah Johnson has accepted this invitation.\n"),
				calendarPart("REPLY", reply),
			),
		},
		{
			// A file to add to a calendar.
			days: 3, mins: 15, from: addr("RH Acme", "rh@acme.com.br"),
			id:      "invite-allday.seed@lowmail.test",
			subject: "Recesso de fim de ano",
			flags:   seen,
			body: multipart("mixed", "invite-allday",
				textQP("Pessoal,\n\nSegue o recesso para adicionar à agenda.\n\nRH\n"),
				attachment("text/calendar", "recesso.ics", allDay),
			),
		},
		{
			days: 4, mins: 60, from: addr("Gabriel Lima", "gabriel.lima@acme.com.br"),
			id:      "invite-recurring.seed@lowmail.test",
			subject: "Convite: Daily do time",
			flags:   seen,
			body: multipart("alternative", "invite-recurring",
				textQP("Gabriel Lima convidou você para Daily do time.\n"),
				calendarPart("REQUEST", recurring),
			),
		},
		{
			// The same invitation in the text and as a file.
			days: 5, mins: 30, from: addr("Emily Chen", "emily.chen@fabrikam.example"),
			id:      "invite-timezone.seed@lowmail.test",
			subject: "Invitation: Partner sync",
			body: multipart("mixed", "invite-tz",
				multipart("alternative", "invite-tz-alt",
					text8Bit("Emily Chen invited you to Partner sync (10:00 New York time).\n"),
					calendarPart("REQUEST", otherZone),
				),
				attachment("application/ics", "invite.ics", otherZone),
			),
		},
		{
			days: 0, mins: 90, from: addr("Sarah Johnson", "sarah@northwind.example"),
			id:      "invite-workshop.seed@lowmail.test",
			subject: "Convite: Workshop de integração",
			body: multipart("alternative", "invite-workshop",
				textQP("Sarah Johnson convidou você para Workshop de integração.\n"),
				calendarPart("REQUEST", workshop),
			),
		},
	}
}
