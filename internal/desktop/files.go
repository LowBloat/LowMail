package desktop

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/service"
)

// safeName is a file name safe on every system: no separators, reserved
// characters, trailing dots or names like ".." and "CON".
func safeName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, name)
	cleaned = strings.TrimRight(strings.TrimSpace(cleaned), ". ")
	stem, _, _ := strings.Cut(cleaned, ".")
	if cleaned == "" || reservedName(strings.ToUpper(strings.TrimSpace(stem))) {
		return strings.TrimRight("attachment-"+cleaned, ".-")
	}
	return cleaned
}

// reservedName reports the names of devices, which Windows opens in every
// folder, whatever comes after the dot.
func reservedName(stem string) bool {
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	port, ok := strings.CutPrefix(stem, "COM")
	if !ok {
		port, ok = strings.CutPrefix(stem, "LPT")
	}
	return ok && len(port) == 1 && '1' <= port[0] && port[0] <= '9'
}

// executables are the file types that run code when opened with their default
// app, on any system: a file may be on its way to another computer.
var executables = strings.Fields(`
	exe com scr bat cmd pif msi msp mst msix appx appxbundle msixbundle js jse vb vbs vbe ws wsf wsh wsc sct ps1 psm1 hta
	lnk url reg cpl msc jar jnlp scf inf dll sys gadget application appref-ms settingcontent-ms library-ms search-ms
	diagcab iso img vhd vhdx chm xll
	py pyw pyc pyz pyzw rb rbw pl ahk au3 psc1 msu ppkg appinstaller searchconnector-ms website diagcfg diagpkg rdp wsb theme
	themepack deskthemepack hlp ocx
	sh command app pkg dmg terminal workflow action scpt fileloc inetloc webloc desktop appimage run bin deb rpm
	tool mpkg mobileconfig prefpane saver scptd shortcut afploc smbloc ftploc flatpakref flatpakrepo flatpak snap`)

func isExecutable(name string) bool {
	dot := strings.LastIndexByte(name, '.')
	return dot >= 0 && slices.Contains(executables, netx.LowerASCII(name[dot+1:]))
}

// writeDownload writes a file that came from a message, and marks it as such:
// Office then opens it in Protected View and SmartScreen checks it.
func writeDownload(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return apperr.NewInternal("The file could not be saved.").WithDetail(err.Error())
	}
	markFromInternet(path)
	return nil
}

var errTooLarge = apperr.New(apperr.TooLarge, "Files can have at most 50 MB.")

func (a *App) upload(ctx context.Context, account, name, contentType string, data []byte) (*model.Upload, error) {
	if len(data) > service.MaxUpload {
		return nil, errTooLarge
	}
	c, err := a.client(ctx, account, "")
	if err != nil {
		return nil, err
	}
	upload, err := c.AddUpload(name, contentType, data)
	if err != nil {
		return nil, err
	}
	return &upload, nil
}

const (
	// transfersMax is how many files may arrive in pieces at the same time.
	transfersMax = 8
	// transferIdle is after how long without a piece a transfer is given up:
	// the page was reloaded, or could not read the file to its end.
	transferIdle = 5 * time.Minute
)

// transfers are the files that arrive in pieces: one call of the page carries
// at most 64 MB, base64 included, and nothing shows how far it got.
type transfers struct {
	mu   sync.Mutex
	open map[string]*transfer
}

type transfer struct {
	data []byte
	last time.Time
}

// add keeps one piece of a file. It returns the whole file with the last one.
func (t *transfers) add(id string, piece []byte, more bool) (data []byte, whole bool, err error) {
	if id == "" {
		return piece, true, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(t.open, func(_ string, f *transfer) bool { return now.Sub(f.last) > transferIdle })
	f := t.open[id]
	if f == nil {
		if len(t.open) >= transfersMax {
			return nil, false, apperr.NewInvalid("Too many files at the same time.")
		}
		if t.open == nil {
			t.open = map[string]*transfer{}
		}
		f = &transfer{}
		t.open[id] = f
	}
	if len(f.data)+len(piece) > service.MaxUpload {
		delete(t.open, id)
		return nil, false, errTooLarge
	}
	f.data, f.last = append(f.data, piece...), now
	if more {
		return nil, false, nil
	}
	delete(t.open, id)
	return f.data, true, nil
}

// pickUploads picks files with the native dialog and attaches them.
func (a *App) pickUploads(ctx context.Context, account string) ([]model.Upload, error) {
	c, err := a.client(ctx, account, "")
	if err != nil {
		return nil, err
	}
	paths, err := a.host.pickFiles()
	if err != nil {
		return nil, apperr.NewInternal("The file could not be read.").WithDetail(err.Error())
	}
	if a.mobile {
		// Android's picker leaves copies in a folder of the app.
		defer func() {
			for _, path := range paths {
				_ = os.Remove(path)
			}
		}()
	}
	var uploads []model.Upload
	for _, path := range paths {
		data, err := readUpload(path)
		if err != nil {
			return nil, err
		}
		upload, err := c.AddUpload(filepath.Base(path), "", data)
		if err != nil {
			return nil, err
		}
		uploads = append(uploads, upload)
	}
	return uploads, nil
}

// readUpload reads a file to attach. One too large is refused before it fills
// the memory.
func readUpload(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err == nil && info.Size() > service.MaxUpload {
		return nil, errTooLarge
	}
	var data []byte
	if err == nil {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, apperr.NewNotFound("The file could not be read.").WithDetail(err.Error())
	}
	return data, nil
}

// saveAttachment asks where to save an attachment; false when cancelled.
func (a *App) saveAttachment(ctx context.Context, m ofMessage) (bool, error) {
	file, err := a.attachment(ctx, m)
	if err != nil {
		return false, err
	}
	return a.host.saveFile(safeName(file.Name), file.Data)
}

func (a *App) attachment(ctx context.Context, m ofMessage) (service.File, error) {
	c, err := a.client(ctx, m.AccountID, "")
	if err != nil {
		return service.File{}, err
	}
	return c.Attachment(ctx, m.Folder, m.UID, m.Part)
}

// openAttachment opens an attachment with the user's app for it. On Android it
// is saved instead, for the user to open from there.
func (a *App) openAttachment(ctx context.Context, m ofMessage) error {
	if a.mobile {
		_, err := a.saveAttachment(ctx, m)
		return err
	}
	file, err := a.attachment(ctx, m)
	if err != nil {
		return err
	}
	// Opening a program would run it: never straight from a message.
	name := safeName(file.Name)
	if isExecutable(name) {
		return apperr.NewInvalid("This kind of file can run programs on the computer, so LowMail does not open it. " +
			"Save it and open it yourself only if you trust the sender.").WithCode("fileRuns")
	}
	dir := filepath.Join(a.folders.attachments, strings.ReplaceAll(uuid.NewString(), "-", ""))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return apperr.NewInternal("The temporary folder could not be created.").WithDetail(err.Error())
	}
	path := filepath.Join(dir, name)
	if err := writeDownload(path, file.Data); err != nil {
		return err
	}
	if err := a.openFile(path); err != nil {
		return apperr.NewInternal("No app opens this kind of file.").WithCode("openFailed").WithDetail(errorText(err))
	}
	return nil
}

// saveMessage saves a message as an .eml file; false when cancelled.
func (a *App) saveMessage(ctx context.Context, m ofMessage) (bool, error) {
	c, err := a.client(ctx, m.AccountID, "")
	if err != nil {
		return false, err
	}
	raw, err := c.Raw(ctx, m.Folder, m.UID)
	if err != nil {
		return false, err
	}
	return a.host.saveFile(safeName(service.EMLName(raw)), raw)
}
