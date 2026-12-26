package store

import (
	"compress/gzip"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

// alice owns everything in testdata/v0.3.0.db: the data folder of the demo
// server of LowMail 0.3.0, killed while it ran, so all of it is still in the
// write-ahead log. v0.3.0.json is what its API answered just before.
const alice = "alice@lowmail.test"

// unpack copies the database to a folder of the test and returns its path.
func unpack(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lowmail.db")
	for _, suffix := range []string{"", "-wal"} {
		in := must(os.Open("testdata/v0.3.0.db" + suffix + ".gz"))
		data := must(io.ReadAll(must(gzip.NewReader(in))))
		check(t, in.Close())
		check(t, os.WriteFile(path+suffix, data, 0o600))
	}
	return path
}

// answers is what the API said, by method.
func answers(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	check(t, json.Unmarshal(must(os.ReadFile("testdata/v0.3.0.json")), &out))
	return out
}

// plain is v as the interface gets it.
func plain(v any) (out any) {
	if err := json.Unmarshal(must(json.Marshal(v)), &out); err != nil {
		panic(err)
	}
	return out
}

func TestOpensADatabaseLeftByACrash(t *testing.T) {
	for _, shm := range []string{"", strings.Repeat("\xaa", 32<<10)} {
		path := unpack(t)
		if shm != "" {
			// The index of the log a crash leaves cannot be trusted.
			check(t, os.WriteFile(path+"-shm", []byte(shm), 0o600))
		}
		for range 2 {
			s := must(Open(path))
			comparesWithTheAPI(t, s)
			check(t, s.Close())
			if _, err := os.Stat(path + "-wal"); !os.IsNotExist(err) {
				t.Error("the log is written back when the last connection closes:", err)
			}
		}
	}
}

func comparesWithTheAPI(t *testing.T, s *Store) {
	t.Helper()
	api := answers(t)
	same := func(method string, got any) {
		t.Helper()
		if got = plain(got); !reflect.DeepEqual(got, api[method]) {
			t.Errorf("%s:\n got %v\nwant %v", method, got, api[method])
		}
	}
	settings, ok, err := s.Value[any](alice, "settings")
	if !ok || err != nil {
		t.Error("settings", ok, err)
	}
	same("settings.get", settings)
	same("identities.list", must(s.Identities(alice)))
	contacts := must(s.Contacts(alice, "", true, 5000))
	same("contacts.list", contacts)
	same("contacts.groups", must(s.ContactGroups(alice)))
	same("labels.list", map[string]any{"labels": must(s.Labels(alice)), "canCreate": true})
	same("searches.list", must(s.SavedSearches(alice)))

	// Scheduled messages with their files.
	list := must(s.Scheduled(alice))
	type item struct {
		ID         string          `json:"id"`
		SendAt     int64           `json:"sendAt"`
		Status     ScheduledState  `json:"status"`
		Subject    string          `json:"subject"`
		Recipients []model.Address `json:"recipients"`
		Files      int             `json:"files"`
	}
	var items []item
	for _, r := range list {
		items = append(items, item{r.ID, r.SendAt, r.State, r.Draft.Subject, append(r.Draft.To, r.Draft.Cc...), len(r.Draft.Attachments)})
	}
	same("scheduled.list", items)
	withFiles := list[1]
	if !withFiles.SaveCopy || list[0].SaveCopy || withFiles.Error != nil || withFiles.Draft.FollowUp == nil || *withFiles.Draft.FollowUp.AfterMs != 3*24*3600*1000 ||
		withFiles.Draft.Attachments[0].Filename != "relatório.bin" {
		t.Errorf("%+v", withFiles)
	}
	equal(t, "files", must(s.ScheduledFiles(alice, withFiles.ID)), [][]byte{[]byte("um arquivo\x00com zero\xff\xfe\x00"), {}})

	var followUps []any
	for _, f := range must(s.FollowUps(alice)) {
		followUps = append(followUps, map[string]any{
			"id": f.ID, "kind": f.Kind, "messageId": f.MessageID, "folder": f.Folder, "uid": f.UID, "subject": f.Subject, "people": f.People,
			"sentAt": f.SentAt, "dueAt": f.DueAt, "due": f.State == FollowUpDue,
		})
	}
	same("followups.list", followUps)

	snoozes := must(s.Snoozes(alice))
	if len(snoozes) != 2 || snoozes[0].State != Snoozed || snoozes[0].Origin != "INBOX" || snoozes[0].MessageID == nil || snoozes[0].UID == 0 {
		t.Errorf("%+v", snoozes)
	}

	// Keys.
	secrets, publics := must(s.PGPSecrets(alice)), must(s.PGPPublics(alice))
	fingerprint := api["pgp.status"].(map[string]any)["keys"].([]any)[0].(map[string]any)["fingerprint"]
	if len(secrets) != 1 || secrets[0].Fingerprint != fingerprint || secrets[0].Email != alice || !strings.Contains(secrets[0].Armored, "PRIVATE KEY") {
		t.Errorf("%+v", secrets)
	}
	if len(publics) != 1 || publics[0].Fingerprint != fingerprint || len(publics[0].KeyIDs) != 2 || publics[0].Source != "import" ||
		!strings.Contains(publics[0].Armored, "PUBLIC KEY") {
		t.Errorf("%+v", publics)
	}

	// Calendars and contacts of the server.
	dav := api["dav.status"].(map[string]any)
	var hrefs []any
	for _, kind := range []string{"addressBooks", "calendars"} {
		for _, c := range dav[kind].([]any) {
			hrefs = append(hrefs, c.(map[string]any)["href"])
		}
	}
	collections := must(s.DAVCollections(alice))
	if len(collections) != len(hrefs) || len(hrefs) < 3 {
		t.Fatalf("%+v, %v", collections, hrefs)
	}
	events := 0
	for i, c := range collections {
		if c.Href != hrefs[i] || c.SyncToken == nil {
			t.Errorf("%+v is not %v", c, hrefs[i])
		}
		events += len(must(s.DAVEventTags(alice, c.Href)))
	}
	if all := must(s.DAVEventsBetween(alice, 0, 1<<60)); len(all) != events || events == 0 {
		t.Error("events", len(all), events)
	}
	cards := must(s.DAVCards(alice))
	if len(cards) == 0 {
		t.Error("no cards")
	}
	for _, card := range cards {
		must(s.Contact(alice, card.ContactID))
	}
	n, _, err := s.first(sqlite.Int64, "SELECT COUNT(*) FROM unsubscribed WHERE owner = ?1 AND method = 'mail' AND at > 0", alice)
	if n != 1 || err != nil {
		t.Error("unsubscribed", n, err)
	}
	equal(t, "owners", must(s.OwnersWithTimers()), []string{alice})
}

// The version before must be able to open what this one wrote.
func TestSchemaIsTheSame(t *testing.T) {
	read := func(s *Store) (out []string) {
		check(t, s.do(func(c *sqlite.Conn) error {
			// The web server's push_ tables are its own.
			tables := must(c.All(sqlite.Text, "SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL AND name NOT LIKE 'push%' ORDER BY type, name"))
			settings := must(c.All(sqlite.Text, `SELECT journal_mode FROM pragma_journal_mode UNION ALL SELECT encoding FROM pragma_encoding
				UNION ALL SELECT user_version FROM pragma_user_version UNION ALL SELECT auto_vacuum FROM pragma_auto_vacuum
				UNION ALL SELECT page_size FROM pragma_page_size`))
			out = append(tables, settings...)
			return nil
		}))
		check(t, s.Close())
		return out
	}
	old := read(must(Open(unpack(t))))
	equal(t, "schema", read(must(Open(filepath.Join(t.TempDir(), "new.db")))), old)
	if len(old) < len(ownerTables)+5 {
		t.Error(old)
	}
}
