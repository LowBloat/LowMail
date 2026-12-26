package message

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/sanitize"
)

const (
	// maxInlineImage is the size in bytes over which an image does not go
	// into the body.
	maxInlineImage = 8 << 20
	// maxRepeats is how many bytes of images may be there a second time: a
	// small message can name a large image very often.
	maxRepeats = 32 << 20
)

// images puts the images of a message into its body as data: addresses. The
// sanitizer reads and writes the body several times, so it sees a short
// stand-in for each image, and the data comes in after it.
type images struct {
	// seed begins every stand-in. A sender cannot know it.
	seed string
	list [][]byte
}

// numberLen is the length of the number that ends a stand-in.
const numberLen = 10

func newImages() *images { return &images{seed: "LowMail" + rand.Text()} }

// add gives the address for the image in a part; false when it is no image
// or a very large one.
func (im *images) add(part *mailparse.Part) (string, bool) {
	contentType := contentTypeOf(part)
	if !strings.HasPrefix(contentType, "image/") || strings.ContainsFunc(contentType, notInType) {
		return "", false
	}
	data := part.Decoded()
	if len(data) > maxInlineImage {
		return "", false
	}
	im.list = append(im.list, data)
	return fmt.Sprintf("data:%s;base64,%s%0*d", contentType, im.seed, numberLen, len(im.list)-1), true
}

// shownEverywhere says that every browser shows images of a type. Phones and
// scanners also send others (HEIC, TIFF), which only some do.
func shownEverywhere(contentType string) bool {
	switch strings.TrimPrefix(contentType, "image/") {
	case "png", "apng", "jpeg", "jpg", "pjpeg", "gif", "webp", "bmp", "svg+xml", "avif", "x-icon", "vnd.microsoft.icon":
		return true
	}
	return false
}

// notInType tells the characters that would end an address in HTML or the
// type in it.
func notInType(c rune) bool {
	return c <= ' ' || c >= 0x7f || strings.ContainsRune(`"'<>&;,()\`, c)
}

// place writes the images in the place of their stand-ins.
func (im *images) place(html string) string {
	pieces := strings.Split(html, im.seed)
	if len(pieces) == 1 {
		return html
	}
	blank := sanitize.BlockedImage[strings.LastIndexByte(sanitize.BlockedImage, ',')+1:]
	placed := make([]bool, len(im.list))
	left := maxRepeats
	out := []byte(pieces[0])
	for _, piece := range pieces[1:] {
		n, err := strconv.Atoi(piece[:min(numberLen, len(piece))])
		if err != nil || len(piece) < numberLen || n >= len(im.list) {
			out = append(out, piece...)
			continue
		}
		data := im.list[n]
		if placed[n] && len(data) > left {
			out = append(out, blank...)
		} else {
			if placed[n] {
				left -= len(data)
			}
			placed[n] = true
			out = base64.StdEncoding.AppendEncode(out, data)
		}
		out = append(out, piece[numberLen:]...)
	}
	return string(out)
}
