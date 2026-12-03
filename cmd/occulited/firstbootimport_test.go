package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hobbyquaker/occulited/internal/favorites"
	"github.com/hobbyquaker/occulited/internal/httpapi"
	"github.com/hobbyquaker/occulited/internal/meta"
	"github.com/hobbyquaker/occulited/internal/system"
)

// B-170: a marker that records a failed import is retried only while the retry can happen - the
// store empty, the file there. Otherwise it is given up once, in the marker, and never logged
// again; before, every start logged the old error as "trying again" and tried nothing.
func TestFirstBootImportFailedMarker(t *testing.T) {
	const oldErr = "open /etc/config/homematic.regadom: permission denied"
	failed := `{"at":"2026-09-06T21:39:25+02:00","source":"/etc/config/homematic.regadom","error":"` + oldErr + `","disabled_addons":["redmatic"]}`
	for _, tc := range []struct {
		name      string
		marker    string
		regadom   bool // an (unparsable) homematic.regadom is there
		named     bool // the store holds a room already
		wantNil   bool
		wantGave  string
		wantLog   string
		wantError bool // the marker still records an error that will be retried
	}{
		{name: "store holds names", marker: failed, regadom: true, named: true, wantNil: true, wantGave: "the store holds names already", wantLog: "not tried again"},
		{name: "file gone", marker: failed, wantNil: true, wantGave: "the ReGa database is gone", wantLog: "not tried again"},
		{name: "retry possible", marker: failed, regadom: true, wantLog: "trying again", wantError: true},
		{name: "given up earlier", marker: `{"error":"x","gave_up":"the store holds names already"}`, regadom: true, wantNil: true, wantGave: "the store holds names already"},
		{name: "succeeded earlier", marker: `{"objects":3}`, regadom: true, named: true},
		{name: "no marker, store holds names", regadom: true, named: true, wantNil: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state := t.TempDir(), t.TempDir()
			if tc.regadom {
				if err := os.MkdirAll(filepath.Join(root, "etc/config"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "etc/config/homematic.regadom"), []byte("not a regadom"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			marker := filepath.Join(state, "regadom-imported.json")
			if tc.marker != "" {
				if err := os.WriteFile(marker, []byte(tc.marker), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			doc := meta.NewDocument()
			if tc.named {
				doc.Enums["room"].Tree = []*meta.Node{{ID: "kitchen", Name: "Kitchen"}}
			}
			store, err := meta.New(doc, nil)
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))

			fb := firstBootImport(store, system.Root(root), state, log, nil, nil)
			if (fb == nil) != tc.wantNil {
				t.Fatalf("report = %+v, want nil %v", fb, tc.wantNil)
			}
			if tc.wantLog == "" && strings.Contains(logs.String(), "recorded first-boot import") {
				t.Errorf("logged %q", logs.String())
			}
			if tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog) {
				t.Errorf("log %q lacks %q", logs.String(), tc.wantLog)
			}
			var got httpapi.FirstBootImport
			if b, err := os.ReadFile(marker); err == nil {
				if err := json.Unmarshal(b, &got); err != nil {
					t.Fatal(err)
				}
			}
			if got.GaveUp != tc.wantGave {
				t.Errorf("gave_up = %q, want %q", got.GaveUp, tc.wantGave)
			}
			if tc.wantGave != "" && tc.marker == failed && (got.Error != oldErr || len(got.DisabledAddons) != 1) {
				t.Errorf("the given-up marker lost what it recorded: %+v", got)
			}
			if tc.wantError && (got.Error == "" || got.Error == oldErr) {
				t.Errorf("the retry recorded %q, want its own error", got.Error)
			}

			// the next start is silent once the import is given up
			if tc.wantGave != "" {
				logs.Reset()
				if fb := firstBootImport(store, system.Root(root), state, log, nil, nil); fb != nil || logs.Len() != 0 {
					t.Errorf("second start: report %+v, log %q", fb, logs.String())
				}
			}
		})
	}
}

// b191Regadom is a trimmed ReGa database: one channel in a room, on the favorites page of the CCU
// user Admin.
const b191Regadom = `<?xml version="1.0" encoding="iso-8859-1" ?>
<dom>
<interfacemap><count>1</count>
<oid>1036</oid><ifc><obj><id>1036</id><name>HmIP-RF</name><type>458753</type></obj></ifc>
</interfacemap>
<devicemap><count>1</count>
<oid>1400</oid><device><obj><id>1400</id><name>Schaltaktor</name><type>17</type><metadata><count>1</count><property>DEVDESC</property><value>[ADDRESS:&quot;0001D0000000B2&quot;,CHILDREN:{&quot;0001D0000000B2:1&quot;},INTERFACE:&quot;3014F711A0&quot;]</value></metadata></obj></device>
</devicemap>
<channelmap><count>1</count>
<oid>1401</oid><channel><obj><id>1401</id><name>Licht</name><type>33</type><metadata><count>1</count><property>DEVDESC</property><value>[ADDRESS:&quot;0001D0000000B2:1&quot;,PARENT:&quot;0001D0000000B2&quot;]</value></metadata></obj></channel>
</channelmap>
<hssdpmap><count>1</count>
<oid>1403</oid><dp><obj><id>1403</id><name>HmIP-RF.0001D0000000B2:1.STATE</name><type>393281</type></obj></dp>
</hssdpmap>
<usermap><count>1</count>
<oid>1004</oid><user><obj><id>1004</id><name>Admin</name><type>129</type></obj><userlevel>8</userlevel><name></name><favorite>65535</favorite></user>
</usermap>
<favoritemap><count>1</count>
<oid>1033</oid><favorite><enum><obj><id>1033</id><name>_USER1004</name><type>10485763</type></obj><entype>6</entype><enel><count>1</count><oid>1401</oid><ot>33</ot></enel></enum></favorite>
</favoritemap>
<enummap><count>3</count>
<oid>201</oid><enum><obj><id>201</id><name>Favoriten</name><type>3</type></obj><entype>5</entype><enel><count>1</count><oid>1033</oid><ot>10485763</ot></enel></enum>
<oid>101</oid><enum><obj><id>101</id><name>Rooms</name><type>3</type></obj><entype>1</entype><enel><count>1</count><oid>1020</oid><ot>3</ot></enel></enum>
<oid>1020</oid><enum><obj><id>1020</id><name>Flur</name><type>3</type></obj><entype>2</entype><enel><count>1</count><oid>1401</oid><ot>33</ot></enel></enum>
</enummap>
</dom>
`

// B-191: the favorites sync gives every account a node before the first-boot import looks at the
// store; those nodes alone are no names, and the import runs. The sync after it brings the
// accounts' nodes back (the import's favorites enum replaced them) and hands the CCU user's page
// to the account of that name. A store that holds names skips the import and says so.
func TestFirstBootImportAccountNodesOnly(t *testing.T) {
	accounts := []favorites.Account{{ID: "8c6976e5", Name: "admin"}, {ID: "aa11bb22", Name: "kiosk"}}
	for _, tc := range []struct {
		name       string
		prepare    func(t *testing.T, s *meta.Store)
		wantImport bool
		wantLog    string
	}{
		{name: "empty store", wantImport: true},
		{name: "only the accounts' favorite nodes", prepare: func(t *testing.T, s *meta.Store) {}, wantImport: true},
		{name: "a waiting favorite node too", prepare: func(t *testing.T, s *meta.Store) {
			if _, _, err := s.CreateNode(nil, favorites.EnumID, nil, "w1", "guest", "", nil); err != nil {
				t.Fatal(err)
			}
		}, wantImport: true},
		{name: "a favorite node with a child", prepare: func(t *testing.T, s *meta.Store) {
			parent := favorites.EnumID + "/8c6976e5"
			if _, _, err := s.CreateNode(nil, favorites.EnumID, &parent, "sub", "Sub", "", nil); err != nil {
				t.Fatal(err)
			}
		}, wantLog: "import skipped, the store holds names already"},
		{name: "a room", prepare: func(t *testing.T, s *meta.Store) {
			if _, _, err := s.CreateNode(nil, "room", nil, "kitchen", "Kitchen", "", nil); err != nil {
				t.Fatal(err)
			}
		}, wantLog: "import skipped, the store holds names already"},
		{name: "an object", prepare: func(t *testing.T, s *meta.Store) {
			if _, _, err := s.PutObject(nil, "HmIP-RF.0001D0000000B9:1", "Lampe", nil, nil); err != nil {
				t.Fatal(err)
			}
		}, wantLog: "import skipped, the store holds names already"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, state := t.TempDir(), t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "etc/config"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "etc/config/homematic.regadom"), []byte(b191Regadom), 0o644); err != nil {
				t.Fatal(err)
			}
			store, err := meta.New(meta.NewDocument(), nil)
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			sync := &favorites.Sync{Store: store, Log: log}
			if tc.prepare != nil {
				sync.Run(accounts) // what main does at start once users.json is there
				tc.prepare(t, store)
			}
			if got := importSettled(system.Root(root), store, state); got == tc.wantImport {
				t.Errorf("importSettled = %v before the import, want %v", got, !tc.wantImport)
			}
			synced := 0
			fb := firstBootImport(store, system.Root(root), state, log, nil, func() { synced++; sync.Run(accounts) })
			marker := filepath.Join(state, "regadom-imported.json")
			_, markerErr := os.Stat(marker)
			snap := store.Snapshot()
			if !tc.wantImport {
				if fb != nil || synced != 0 || markerErr == nil {
					t.Fatalf("import ran: report %+v, synced %d, marker %v", fb, synced, markerErr)
				}
				if !strings.Contains(logs.String(), tc.wantLog) {
					t.Errorf("log %q lacks %q", logs.String(), tc.wantLog)
				}
				if _, ok := snap.Objects["HmIP-RF.0001D0000000B2:1"]; ok {
					t.Error("the database's channel is in the store")
				}
				return
			}
			if fb == nil || fb.Error != "" || markerErr != nil {
				t.Fatalf("import did not run: report %+v, marker %v, log %q", fb, markerErr, logs.String())
			}
			if synced != 1 {
				t.Errorf("synced %d times after the import, want 1", synced)
			}
			o := snap.Objects["HmIP-RF.0001D0000000B2:1"]
			if o == nil || o.Name != "Licht" {
				t.Fatalf("channel = %+v", o)
			}
			if !slices.ContainsFunc(o.Enums, func(p string) bool { return strings.HasPrefix(p, "room/") }) {
				t.Errorf("channel enums %v lack its room", o.Enums)
			}
			// the CCU user Admin's page is the account admin's now, and every account has its node
			if !slices.Contains(o.Enums, favorites.EnumID+"/8c6976e5") {
				t.Errorf("channel enums %v: Admin's favorite not adopted by the account", o.Enums)
			}
			nodes := map[string]string{}
			for _, n := range snap.Enums[favorites.EnumID].Tree {
				nodes[n.ID] = n.Name
			}
			if nodes["8c6976e5"] != "admin" || nodes["aa11bb22"] != "kiosk" {
				t.Errorf("favorite nodes %v, want both accounts", nodes)
			}
			if !importSettled(system.Root(root), store, state) {
				t.Error("importSettled false after the import")
			}
			// the next start does not import again
			if fb2 := firstBootImport(store, system.Root(root), state, log, nil, func() { synced++ }); fb2 == nil || synced != 1 {
				t.Errorf("second start: report %+v, synced %d", fb2, synced)
			}
		})
	}
}
