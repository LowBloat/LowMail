package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

const (
	// MaxUpload is the largest file that can be attached, in bytes.
	MaxUpload = 50 * 1024 * 1024
	// maxUploads is what the files waiting to be sent may take in all.
	maxUploads = 200 * 1024 * 1024
	// uploadTTL is how long a file waits for its message.
	uploadTTL = 24 * time.Hour
)

// uploads are the files of messages being written, in memory. The zero value
// is ready to use.
type uploads struct {
	mu   sync.Mutex
	byID map[string]upload
}

type upload struct {
	model.Upload
	data []byte
	at   time.Time
}

func (u *uploads) add(filename, contentType string, data []byte) (model.Upload, error) {
	if len(data) > MaxUpload {
		return model.Upload{}, apperr.New(apperr.TooLarge, "Files can have at most 50 MB.")
	}
	filename = strings.NewReplacer("/", "_", `\`, "_", "\x00", "_").Replace(filename)
	if strings.Contains(contentType, "/") {
		contentType = netx.LowerASCII(contentType)
	} else {
		contentType = guessType(filename)
	}
	added := upload{
		Upload: model.Upload{ID: uuid.NewString(), Filename: filename, ContentType: contentType, Size: uint64(len(data))},
		data:   data,
		at:     time.Now(),
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	total := len(data)
	for id, old := range u.byID {
		if time.Since(old.at) >= uploadTTL {
			delete(u.byID, id)
			continue
		}
		total += len(old.data)
	}
	if total > maxUploads {
		return model.Upload{}, apperr.New(apperr.TooLarge, "Too many attached files. Send or discard some messages first.")
	}
	if u.byID == nil {
		u.byID = map[string]upload{}
	}
	u.byID[added.ID] = added
	return added.Upload, nil
}

// get returns a file, whose bytes are shared and must not be changed; false
// when it is gone.
func (u *uploads) get(id string) (info model.Upload, data []byte, ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	found, ok := u.byID[id]
	return found.Upload, found.data, ok
}

// remove forgets files that are not needed any more; unknown ids are fine.
func (u *uploads) remove(ids ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, id := range ids {
		delete(u.byID, id)
	}
}

// resolveAttachments gets the bytes of the files of a draft, in its order:
// uploads, parts of messages and whole messages.
func (c *Client) resolveAttachments(ctx context.Context, list []model.DraftAttachment) ([]model.ResolvedAttachment, error) {
	var files []model.ResolvedAttachment
	for i := range list {
		a := &list[i]
		data, err := c.attached(ctx, a)
		if err != nil {
			return nil, err
		}
		files = append(files, model.ResolvedAttachment{
			Filename: a.Filename, ContentType: a.ContentType, Bytes: data, Inline: a.Inline, ContentID: a.ContentID,
		})
	}
	return files, nil
}

// attached is the content of a file of a draft. It may be shared: it must not
// be changed.
func (c *Client) attached(ctx context.Context, a *model.DraftAttachment) ([]byte, error) {
	switch a.Source {
	case model.SourceUpload:
		if _, data, ok := c.uploads.get(a.ID); ok {
			return data, nil
		}
		return nil, expired(a)
	case model.SourcePart:
		file, err := c.attachment(ctx, a.Folder, a.UID, a.Part)
		return file.Data, err
	case model.SourceMessage:
		return c.raw(ctx, a.Folder, a.UID)
	}
	return nil, badParams(missingField("source"))
}

func expired(a *model.DraftAttachment) error {
	return apperr.NewNotFound(fmt.Sprintf(`The attached file "%s" expired. Attach it again.`, a.Filename))
}

// guessType is the MIME type of a file by its extension, for the ones people
// attach most. The system's table is left out: it differs between machines.
func guessType(filename string) string {
	ext := filename[strings.LastIndexByte(filename, '.')+1:]
	if t, ok := typesByExtension[netx.LowerASCII(ext)]; ok {
		return t
	}
	return "application/octet-stream"
}

var typesByExtension = map[string]string{
	"pdf":  "application/pdf",
	"png":  "image/png",
	"jpg":  "image/jpeg",
	"jpeg": "image/jpeg",
	"gif":  "image/gif",
	"webp": "image/webp",
	"svg":  "image/svg+xml",
	"txt":  "text/plain",
	"log":  "text/plain",
	"csv":  "text/csv",
	"html": "text/html",
	"htm":  "text/html",
	"ics":  "text/calendar",
	"vcf":  "text/vcard",
	"eml":  "message/rfc822",
	"zip":  "application/zip",
	"doc":  "application/msword",
	"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xls":  "application/vnd.ms-excel",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"ppt":  "application/vnd.ms-powerpoint",
	"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"odt":  "application/vnd.oasis.opendocument.text",
	"ods":  "application/vnd.oasis.opendocument.spreadsheet",
	"mp3":  "audio/mpeg",
	"mp4":  "video/mp4",
	"json": "application/json",
	"xml":  "application/xml",
}
