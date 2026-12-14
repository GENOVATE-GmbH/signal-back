package cmd

import (
	"database/sql"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GENOVATE-GmbH/signal-back/signal"
	"github.com/GENOVATE-GmbH/signal-back/types"
	"github.com/urfave/cli"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
)

const testPassword = "12345 67890 12345 67890 12345 67890"

type row struct {
	stmt   string
	params []any
}

// extractBackup writes an encrypted backup with the given statements and extracts its database into dir.
func extractBackup(t *testing.T, dir string, rows []row) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "signal-test.backup")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w, err := types.NewWriter(file, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		s := &signal.SqlStatement{Statement: proto.String(r.stmt)}
		for _, p := range r.params {
			switch v := p.(type) {
			case int:
				s.Parameters = append(s.Parameters, &signal.SqlStatement_SqlParameter{IntegerParameter: proto.Uint64(uint64(v))})
			case string:
				s.Parameters = append(s.Parameters, &signal.SqlStatement_SqlParameter{StringParameter: proto.String(v)})
			}
		}
		if err := w.WriteFrame(&signal.BackupFrame{Statement: s}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	file.Close()

	bf, err := types.NewBackupFile(path, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	set := flag.NewFlagSet("extract", flag.ContinueOnError)
	for _, name := range []string{"attachments", "avatars", "stickers", "settings"} {
		set.Bool(name, true, "")
	}
	set.Bool("database", false, "")
	return ExtractFiles(bf, cli.NewContext(cli.NewApp(), set, nil), dir)
}

// Names from the backup must stay inside the output folder.
func TestEscapeFileName(t *testing.T) {
	for _, name := range []string{"../../../etc/passwd", "42 (../../x)", "..", ".", "", "a/b", `a\b`, "ok name.jpg"} {
		got := escapeFileName(name)
		joined := filepath.Join("out", "Avatars", got)
		if got == "" || strings.ContainsAny(got, `/\`) || filepath.Dir(joined) != filepath.Join("out", "Avatars") {
			t.Errorf("escapeFileName(%q) = %q leaves the folder (%s)", name, got, joined)
		}
	}
	if got := escapeFileName("ok name.jpg"); got != "ok name.jpg" {
		t.Errorf("harmless name changed: %q", got)
	}
}

// A contact's profile name must not decide where the avatar is written, and exported files are private.
func TestExtractAvatarStaysInFolder(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(filepath.Join(out, FolderAvatar), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "signal-test.backup")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w, err := types.NewWriter(file, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	text := func(s string) *signal.SqlStatement_SqlParameter {
		return &signal.SqlStatement_SqlParameter{StringParameter: proto.String(s)}
	}
	number := func(n uint64) *signal.SqlStatement_SqlParameter {
		return &signal.SqlStatement_SqlParameter{IntegerParameter: proto.Uint64(n)}
	}
	null := &signal.SqlStatement_SqlParameter{NullParameter: proto.Bool(true)}
	avatar := []byte("\x89PNG\r\n\x1a\n not really an image")
	steps := []error{
		w.WriteFrame(&signal.BackupFrame{Statement: &signal.SqlStatement{Statement: proto.String(
			"CREATE TABLE recipient (_id INTEGER PRIMARY KEY, system_joined_name TEXT, profile_joined_name TEXT, last_profile_fetch INTEGER)")}}),
		w.WriteFrame(&signal.BackupFrame{Statement: &signal.SqlStatement{
			Statement:  proto.String("INSERT INTO recipient VALUES (?,?,?,?)"),
			Parameters: []*signal.SqlStatement_SqlParameter{number(7), null, text("../../../escaped"), number(0)},
		}}),
		w.WriteFrame(&signal.BackupFrame{Avatar: &signal.Avatar{RecipientId: proto.String("7"), Length: proto.Uint32(uint32(len(avatar)))}}),
		w.WriteAttachment(avatar),
		w.Close(),
		file.Close(),
	}
	for _, err := range steps {
		if err != nil {
			t.Fatal(err)
		}
	}

	bf, err := types.NewBackupFile(path, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	set := flag.NewFlagSet("extract", flag.ContinueOnError)
	for _, name := range []string{"attachments", "stickers", "settings"} {
		set.Bool(name, true, "")
	}
	set.Bool("avatars", false, "")
	set.Bool("database", false, "")
	if err := ExtractFiles(bf, cli.NewContext(cli.NewApp(), set, nil), out); err != nil {
		t.Fatal(err)
	}

	outside, _ := filepath.Glob(filepath.Join(dir, "escaped*"))
	if len(outside) != 0 {
		t.Fatalf("avatar written outside the output folder: %v", outside)
	}
	inside, _ := filepath.Glob(filepath.Join(out, FolderAvatar, "7 (*"))
	if len(inside) != 1 {
		t.Fatalf("avatar not in its folder: %v", inside)
	}
	for _, name := range append(inside, filepath.Join(out, filenameDB)) {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Errorf("%s is readable by others: %v", name, info.Mode().Perm())
		}
	}
}

func TestExtractIntoExistingDatabase(t *testing.T) {
	schema := []row{
		{stmt: "CREATE TABLE message (_id INTEGER PRIMARY KEY, date_sent INTEGER, date_received INTEGER, body TEXT)"},
		{stmt: "CREATE INDEX message_date_index ON message (date_sent)"},
		{stmt: "CREATE TABLE remapped (old_id INTEGER, new_id INTEGER)"}, // no key
	}
	message := func(id int, body string) row {
		return row{"INSERT INTO message VALUES (?,?,?,?)", []any{id, 1000 * id, 1000 * id, body}}
	}
	remapped := row{"INSERT INTO remapped VALUES (?,?)", []any{1, 2}}

	dir := t.TempDir()
	count := func(query string) (n int) {
		t.Helper()
		db, err := sql.Open("sqlite", filepath.Join(dir, filenameDB))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	first := append(append([]row{}, schema...), message(1, "eins"), message(2, "zwei"), remapped)
	if err := extractBackup(t, dir, first); err != nil {
		t.Fatal(err)
	}
	if n := count("SELECT count(*) FROM message"); n != 2 {
		t.Fatalf("first export: %d messages, want 2", n)
	}

	// A newer backup into the same database: known rows are skipped, new ones are added.
	second := append(append([]row{}, schema...), message(1, "eins GEÄNDERT"), message(2, "zwei"), message(3, "drei"), remapped, remapped)
	if err := extractBackup(t, dir, second); err != nil {
		t.Fatal(err)
	}
	if n := count("SELECT count(*) FROM message"); n != 3 {
		t.Errorf("second export: %d messages, want 3", n)
	}
	if n := count("SELECT count(*) FROM message WHERE body = 'eins'"); n != 1 {
		t.Error("existing row was overwritten")
	}
	if n := count("SELECT count(*) FROM remapped"); n != 1 {
		t.Errorf("table without key: %d rows, want 1 (not duplicated)", n)
	}

	// Another schema must not be mixed in, and the failed run must leave the database untouched.
	other := []row{{stmt: "CREATE TABLE message (_id INTEGER PRIMARY KEY, date_sent INTEGER, date_received INTEGER, body TEXT, extra TEXT)"}}
	err := extractBackup(t, dir, other)
	if err == nil || !strings.Contains(err.Error(), "different schema") {
		t.Errorf("got %v, want schema error", err)
	}
	if n := count("SELECT count(*) FROM message"); n != 3 {
		t.Errorf("after failed export: %d messages, want 3", n)
	}
}
