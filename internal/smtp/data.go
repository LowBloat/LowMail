package smtp

import (
	"bufio"
	"io"
)

// writeMessage writes raw as the content of DATA, up to the dot that ends
// it. Every line ends in CRLF, whatever raw has: servers do not agree on
// whether a bare CR or LF ends a line, and where they do not, what one of
// them takes for text ("\n.\r\nMAIL FROM:...") is the end of the message and
// a new one, under the user's name, for the next (SMTP smuggling). Then a
// dot that begins a line is doubled (RFC 5321, section 4.5.2).
func writeMessage(to io.Writer, raw []byte) error {
	w := bufio.NewWriterSize(to, 32<<10)
	lineStart := true
	for i, b := range raw {
		switch {
		case b == '\n' && i > 0 && raw[i-1] == '\r': // written with the CR
			continue
		case b == '\r', b == '\n':
			w.WriteString("\r\n")
			lineStart = true
			continue
		case b == '.' && lineStart:
			w.WriteByte('.')
		}
		w.WriteByte(b)
		lineStart = false
	}
	if !lineStart {
		w.WriteString("\r\n")
	}
	w.WriteString(".\r\n")
	return w.Flush()
}
