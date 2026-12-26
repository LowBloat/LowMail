package imap

import (
	"context"
	"fmt"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/netx"
)

// maxInlineLiteral is the longest literal sent without waiting that LITERAL-
// allows (RFC 7888).
const maxInlineLiteral = 4096

// Appended is where a message went in a folder.
type Appended struct {
	UIDValidity uint32
	UID         uint32
}

// Append adds a message to a folder, with flags such as \Seen. It returns
// the place the message got when the server tells (UIDPLUS), else nil.
func (c *Conn) Append(ctx context.Context, path string, flags []string, message []byte) (*Appended, error) {
	command := "APPEND " + Quote(path)
	if len(flags) > 0 {
		command += " (" + strings.Join(flags, " ") + ")"
	}
	if err := checkCommand(command); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, apperr.From(err)
	}
	defer c.limit(ctx)()
	inline := ""
	if c.caps.Has("LITERAL+") || c.caps.Has("LITERAL-") && len(message) <= maxInlineLiteral {
		inline = "+"
	}
	tag, err := c.send(ctx, fmt.Sprintf("%s {%d%s}", command, len(message), inline))
	if err != nil {
		return nil, err
	}
	if inline == "" {
		if err := c.awaitGoAhead(ctx, tag); err != nil {
			return nil, err
		}
	}
	for _, part := range [][]byte{message, []byte("\r\n")} {
		if err := c.write(ctx, part); err != nil {
			return nil, err
		}
	}
	done, err := c.finish(ctx, tag, nil)
	if err != nil {
		return nil, err
	}
	if done.word != "ok" {
		return nil, appendRefused(done)
	}
	if done.code.name == "APPENDUID" {
		if validity, uids := done.code.uids(1); len(uids) > 0 {
			return &Appended{validity, uids[0]}, nil
		}
	}
	return nil, nil
}

// awaitGoAhead reads up to the "+" that asks for the message. A folder that
// does not exist or is full is refused before it.
func (c *Conn) awaitGoAhead(ctx context.Context, tag string) error {
	for {
		r, err := c.next(ctx)
		if err != nil {
			return err
		}
		switch d := r.(type) {
		case goAhead:
			return nil
		case *statusData:
			if d.tag == tag {
				return appendRefused(d)
			}
		}
	}
}

func appendRefused(done *statusData) error {
	if strings.Contains(netx.LowerASCII(done.text), "quota") {
		return apperr.New(apperr.TooLarge, "The mailbox is full.").WithDetail(done.text)
	}
	return apperr.NewServer("The server did not accept the message.").WithDetail(done.text)
}
