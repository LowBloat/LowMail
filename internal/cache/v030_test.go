package cache

import (
	"compress/gzip"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

// testdata/v0.3.0.db is the copy of the demo mail LowMail 0.3.0 kept for
// this owner, left by a server that was killed, so all of it is still in the
// write-ahead log. v0.3.0.json is what its API answered just before.
const alice = "alice@lowmail.test"

// unpack copies the database to a folder of the test and returns its path.
func unpack(t *testing.T) string {
	t.Helper()
	path := FileFor(t.TempDir(), alice)
	for _, suffix := range []string{"", "-wal"} {
		in, err := os.Open("testdata/v0.3.0.db" + suffix + ".gz")
		check(t, err)
		unzip, err := gzip.NewReader(in)
		check(t, err)
		data, err := io.ReadAll(unzip)
		check(t, err)
		check(t, in.Close())
		check(t, os.WriteFile(path+suffix, data, 0o600))
	}
	return path
}

func TestOpensACopyLeftByACrash(t *testing.T) {
	path := unpack(t)
	if name := filepath.Base(path); name != "alice@lowmail.test-6f6210ae68c72aa8.db" {
		t.Error("the file has another name:", name)
	}
	var api struct {
		Status Status `json:"cache.status"`
		List   struct {
			Items       []any    `json:"items"`
			UIDs        []uint32 `json:"uids"`
			UIDValidity uint32   `json:"uidValidity"`
		} `json:"messages.list"`
		Found [][2]any `json:"messages.searchAll"`
	}
	raw, err := os.ReadFile("testdata/v0.3.0.json")
	check(t, err)
	check(t, json.Unmarshal(raw, &api))

	for range 2 {
		c := openTest(t, path, DefaultMaxMB)
		usage, err := c.Usage()
		if err != nil || usage != api.Status.Usage || usage.Bodies != 7 {
			t.Errorf("%+v, %v", usage, err)
		}
		validity, uids, ok, err := c.List("INBOX", model.DefaultSort(), &model.Filter{})
		if err != nil || !ok || validity != api.List.UIDValidity || !slices.Equal(uids, api.List.UIDs) {
			t.Error(validity, uids, ok, err)
		}
		state, _, err := c.FolderState("INBOX")
		if err != nil || state.ModSeq == 0 || state.UIDValidity != validity {
			t.Errorf("%+v, %v", state, err)
		}
		items, err := c.Summaries("INBOX", validity, uids)
		if err != nil || len(items) != len(uids) {
			t.Error(len(items), err)
		}
		for i, want := range api.List.Items {
			text, _ := json.Marshal(items[uids[i]])
			var got any
			check(t, json.Unmarshal(text, &got))
			if !reflect.DeepEqual(got, want) {
				t.Errorf("message %d:\n got %v\nwant %v", uids[i], got, want)
			}
		}
		found, err := c.SearchAll(&model.Filter{Text: "a"}, 300)
		check(t, err)
		var hits [][2]any
		for _, m := range found {
			hits = append(hits, [2]any{m.Folder, float64(m.UID)})
		}
		if !reflect.DeepEqual(hits, api.Found) {
			t.Errorf("found %v, want %v", hits, api.Found)
		}

		// The words of the bodies, and the bodies.
		read := 0
		for _, uid := range uids {
			body, ok, err := c.Body("INBOX", validity, uid)
			check(t, err)
			if ok {
				read++
				if !strings.Contains(string(body), "\r\n\r\n") || !c.HasText("INBOX", uid) {
					t.Error("body", uid)
				}
			}
		}
		if read != 7 {
			t.Error("bodies", read)
		}
		hit := c.uidsWith(t, model.Filter{Text: "reuniao de planejamento do q4", Scope: model.ScopeBody})
		if len(hit) != 1 || !slices.Equal(items[hit[0]].Flags.Keywords, []string{"$label_trabalho"}) {
			t.Error("words of a body", hit)
		}
		type saved struct {
			Folders []model.Folder `json:"folders"`
		}
		if v, ok := c.Value[saved]("folders"); !ok || len(v.Folders) < 3 {
			t.Error("folders", v, ok)
		}
		check(t, c.Close())
	}
	RemoveFiles(filepath.Dir(path), alice)
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 0 {
		t.Error("left behind:", left)
	}
}

// The version before must be able to open what this one wrote.
func TestSchemaIsTheSame(t *testing.T) {
	read := func(path string) (out []string) {
		c := openTest(t, path, 10)
		check(t, c.do(func(q *sqlite.Conn) (err error) {
			out, err = q.All(sqlite.Text, `SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL
				UNION ALL SELECT value FROM meta UNION ALL SELECT k || v FROM search_config
				UNION ALL SELECT journal_mode FROM pragma_journal_mode UNION ALL SELECT user_version FROM pragma_user_version`)
			return err
		}))
		slices.Sort(out)
		return out
	}
	old, fresh := read(unpack(t)), read(filepath.Join(t.TempDir(), "x.db"))
	if !slices.Equal(old, fresh) || len(old) < 15 {
		t.Errorf("got %q\nwant %q", fresh, old)
	}
}
