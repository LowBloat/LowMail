package desktop

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/service"
)

func TestSafeName(t *testing.T) {
	for name, want := range map[string]string{
		"..":                      "attachment",
		"":                        "attachment",
		" . ":                     "attachment",
		"a/b\\c.pdf":              "a_b_c.pdf",
		"con.txt":                 "attachment-con.txt",
		"NUL":                     "attachment-NUL",
		"Com9.tar.gz":             "attachment-Com9.tar.gz",
		"con .txt":                "attachment-con .txt",
		"console.txt":             "console.txt",
		"relatório: final?.pdf":   "relatório_ final_.pdf",
		"x\r\n\x00.txt":           "x___.txt",
		"trailing. . ":            "trailing",
		"note.txt:Zone.Identifie": "note.txt_Zone.Identifie",
	} {
		if got := safeName(name); got != want {
			t.Errorf("safeName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestExecutables(t *testing.T) {
	for name, want := range map[string]bool{
		"fatura.pdf.exe": true,
		"x.JS":           true,
		"setup.MSI":      true,
		"invoice.pyw":    true,
		"fatura.pdf":     false,
		"exe":            false,
		"a.exe.txt":      false,
		"notes":          false,
	} {
		if got := isExecutable(name); got != want {
			t.Errorf("isExecutable(%q) = %v", name, got)
		}
	}
	if len(executables) < 50 {
		t.Errorf("%d types", len(executables))
	}
}

func TestOpenAttachment(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	a.mustCall("account_connect", `{"id":"`+id+`"}`)
	c := a.signedIn()[0]
	args := `{"accountId":"` + id + `","folder":"INBOX","uid":7,"part":"2"}`

	c.file = service.File{Name: "../fatura.pdf", Data: []byte("%PDF")}
	a.mustCall("attachment_open", args)
	call, _ := strings.CutPrefix(a.native.recorded()[0], "open file ")
	if data, err := os.ReadFile(call); err != nil || string(data) != "%PDF" {
		t.Fatalf("opened %q: %v", call, err)
	}
	if name := filepath.Base(call); name != ".._fatura.pdf" {
		t.Errorf("name %q", name)
	}
	if dir := filepath.Dir(call); filepath.Dir(dir) != a.folders.attachments || len(filepath.Base(dir)) != 32 {
		t.Errorf("folder %q", dir)
	}
	if runtime.GOOS == "windows" {
		if mark, err := os.ReadFile(call + ":Zone.Identifier"); err != nil || string(mark) != "[ZoneTransfer]\r\nZoneId=3\r\n" {
			t.Errorf("mark %q, %v", mark, err)
		}
	}

	c.file.Name = "fatura.pdf.exe"
	if _, err := a.call("attachment_open", args); err == nil || err.Kind != apperr.Invalid || err.Code != "fileRuns" {
		t.Errorf("a program: %+v", err)
	}
	if n := len(a.native.recorded()); n != 1 {
		t.Error("a program was opened")
	}
	a.openFile = func(string) error { return apperr.NewInternal("No app.").WithDetail("why") }
	c.file.Name = "x.odt"
	if _, err := a.call("attachment_open", args); err == nil || err.Message != "No app opens this kind of file." || err.Detail != "No app. why" {
		t.Errorf("without an app: %+v", err)
	}

	// Android saves it instead.
	a.mobile = true
	c.file.Name = "fatura.exe"
	a.mustCall("attachment_open", args)
	if got := a.native.recorded()[1]; got != "save fatura.exe: %PDF" {
		t.Errorf("on Android: %s", got)
	}
}

func TestSaveFiles(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	a.mustCall("account_connect", `{"id":"`+id+`"}`)
	a.signedIn()[0].file = service.File{Name: "a:b.txt", Data: []byte("x")}
	message := `{"accountId":"` + id + `","folder":"INBOX","uid":7,"part":"2"}`
	if got := a.mustCall("attachment_save", message); got != "true" || !exists(filepath.Join(a.native.saveTo, "a_b.txt")) {
		t.Errorf("saved: %s", got)
	}
	a.native.saveTo = ""
	for _, command := range []string{"attachment_save", "message_save"} {
		if got := a.mustCall(command, message); got != "false" {
			t.Errorf("%s cancelled: %s", command, got)
		}
	}
	if got := a.mustCall("text_save", `{"filename":"key.asc","text":"olá"}`); got != "false" {
		t.Errorf("text: %s", got)
	}
	if got := a.native.recorded(); got[3] != "save key.asc: olá" {
		t.Errorf("calls %q", got)
	}
	if err := writeDownload(filepath.Join(t.TempDir(), "missing", "x"), nil); apperr.KindOf(err) != apperr.Internal || err.Error() != "The file could not be saved." {
		t.Errorf("a folder that is not there: %v", err)
	}
}

func TestUploads(t *testing.T) {
	a := newTestApp(t)
	id := a.addAccount("ana@example.com")
	a.mustCall("account_connect", `{"id":"`+id+`"}`)
	c := a.signedIn()[0]
	data := base64.StdEncoding.EncodeToString([]byte("olá"))
	got := a.mustCall("upload", `{"accountId":"`+id+`","filename":"a.txt","contentType":"text/plain","data":"`+data+`"}`)
	if got != `{"id":"u","filename":"a.txt","contentType":"text/plain","size":4}` {
		t.Errorf("upload %s", got)
	}

	// The same file in two pieces.
	piece := func(text, more string) string {
		data := base64.StdEncoding.EncodeToString([]byte(text))
		return a.mustCall("upload", `{"accountId":"`+id+`","filename":"b.txt","contentType":"text/plain","transfer":"t1","data":"`+data+`"`+more+`}`)
	}
	if got := piece("um ", `,"more":true`); got != "null" {
		t.Errorf("first piece %s", got)
	}
	if got := piece("dois", ""); got != `{"id":"u","filename":"b.txt","contentType":"text/plain","size":7}` {
		t.Errorf("last piece %s", got)
	}

	if got := a.mustCall("upload_pick", `{"accountId":"`+id+`"}`); got != "[]" {
		t.Errorf("cancelled: %s", got)
	}
	picked := filepath.Join(t.TempDir(), "foto.jpg")
	if err := os.WriteFile(picked, []byte("jpg"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.native.picked = []string{picked}
	a.mustCall("upload_pick", `{"accountId":"`+id+`"}`)
	if !slices.Equal(c.uploads, []string{"a.txt text/plain olá", "b.txt text/plain um dois", "foto.jpg  jpg"}) {
		t.Errorf("uploads %q", c.uploads)
	}
	if !exists(picked) {
		t.Error("the user's file is gone")
	}
	a.mobile = true
	a.mustCall("upload_pick", `{"accountId":"`+id+`"}`)
	if exists(picked) {
		t.Error("the copy Android made is still there")
	}
	if _, err := a.call("upload_pick", `{"accountId":"`+id+`"}`); err == nil || err.Kind != apperr.NotFound {
		t.Errorf("a missing file: %+v", err)
	}

	// Too large: refused without reading it. The file has no content on disk.
	large := filepath.Join(t.TempDir(), "large")
	file, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := file.Truncate(service.MaxUpload + 1); err != nil {
		t.Skip(err)
	}
	a.native.picked = []string{large}
	a.mobile = false
	if _, err := a.call("upload_pick", `{"accountId":"`+id+`"}`); err == nil || *err != *errTooLarge {
		t.Errorf("a large file: %+v", err)
	}
	if _, err := a.upload(t.Context(), id, "x", "", bytes.Repeat([]byte{0}, service.MaxUpload+1)); err != errTooLarge {
		t.Errorf("a large upload: %v", err)
	}
}

func TestCleanAttachments(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	add := func(name string, folderAge, fileAge time.Duration) {
		folder := filepath.Join(dir, name)
		file := filepath.Join(folder, "x.txt")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(file, now.Add(-fileAge), now.Add(-fileAge))
		os.Chtimes(folder, now.Add(-folderAge), now.Add(-folderAge))
	}
	const day = 24 * time.Hour
	add("old", 8*day, 8*day)
	add("edited", 8*day, day)
	add("new", 0, 0)
	cleanAttachments(dir, now)
	cleanAttachments(filepath.Join(dir, "missing"), now)
	cleanAttachments("", now)
	if exists(filepath.Join(dir, "old")) || !exists(filepath.Join(dir, "edited")) || !exists(filepath.Join(dir, "new")) {
		t.Error("the wrong folders were removed")
	}
}

func TestFolders(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOWMAIL_DATA_DIR", dir)
	t.Setenv("LOWMAIL_WEBVIEW_DATA", filepath.Join(dir, "profile"))
	got, err := findFolders()
	want := folders{data: dir, attachments: filepath.Join(dir, "attachments"), webview: filepath.Join(dir, "profile"), test: true}
	if err != nil || got != want {
		t.Errorf("with a folder of its own: %+v, %v", got, err)
	}
	t.Setenv("LOWMAIL_DATA_DIR", "")
	t.Setenv("LOWMAIL_WEBVIEW_DATA", "")
	for _, name := range []string{"APPDATA", "LOCALAPPDATA", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, filepath.Join(dir, name))
	}
	t.Setenv("HOME", dir)
	got, err = findFolders()
	switch runtime.GOOS {
	case "windows":
		local := filepath.Join(dir, "LOCALAPPDATA", appID)
		want = folders{data: filepath.Join(dir, "APPDATA", appID), attachments: filepath.Join(local, "attachments"), webview: filepath.Join(local, "WebView")}
	case "darwin":
		caches := filepath.Join(dir, "Library", "Caches", appID)
		want = folders{data: filepath.Join(dir, "Library", "Application Support", appID), attachments: filepath.Join(caches, "attachments"), webview: filepath.Join(caches, "WebView")}
	default:
		caches := filepath.Join(dir, "XDG_CACHE_HOME", appID)
		want = folders{data: filepath.Join(dir, "XDG_DATA_HOME", appID), attachments: filepath.Join(caches, "attachments"), webview: filepath.Join(caches, "WebView")}
	}
	if err != nil || got != want {
		t.Errorf("the user's: %+v, %v", got, err)
	}
}
