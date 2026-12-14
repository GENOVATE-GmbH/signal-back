package cmd

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/GENOVATE-GmbH/signal-back/archive"
	"github.com/GENOVATE-GmbH/signal-back/archivepb"
)

const archiveKey = "dtjs858asj6tv0jzsqrsmj0ubp335pisj98e9ssnss8myoc08drhtcktyawvx45l"

// The query signal-diary runs against signal.db, written for the Android schema.
const diaryQuery = `
SELECT COALESCE(g.title, NULLIF(c.system_joined_name, ''), c.profile_joined_name, '?') || '|' ||
       CASE WHEN (m.type & 31) IN (2, 11, 21, 22, 23, 24, 25, 26) THEN 'me'
            ELSE COALESCE(NULLIF(s.system_joined_name, ''), s.profile_joined_name, '?') END || '|' || m.body
FROM message m
JOIN thread t ON t._id = m.thread_id
JOIN recipient c ON c._id = t.recipient_id
LEFT JOIN groups g ON g.recipient_id = c._id
LEFT JOIN recipient s ON s._id = m.from_recipient_id
WHERE m.body <> ''
ORDER BY m.date_sent`

// archiveFrames builds a small backup. Ids start at offset: a later backup numbers the
// same contacts and chats differently.
func archiveFrames(offset uint64, extra bool) []*archivepb.Frame {
	self, mara, jonas, group := offset+1, offset+2, offset+3, offset+4
	direct, groupChat := offset+10, offset+11
	recipient := func(r *archivepb.Recipient) *archivepb.Frame {
		return &archivepb.Frame{Item: &archivepb.Frame_Recipient{Recipient: r}}
	}
	chat := func(id, recipient uint64) *archivepb.Frame {
		return &archivepb.Frame{Item: &archivepb.Frame_Chat{Chat: &archivepb.Chat{Id: id, RecipientId: recipient}}}
	}
	message := func(chat, author, sent uint64, outgoing bool, body string) *archivepb.Frame {
		item := &archivepb.ChatItem{ChatId: chat, AuthorId: author, DateSent: sent,
			Item: &archivepb.ChatItem_StandardMessage{StandardMessage: &archivepb.StandardMessage{Text: &archivepb.Text{Body: body}}}}
		if outgoing {
			item.DirectionalDetails = &archivepb.ChatItem_Outgoing{Outgoing: &archivepb.ChatItem_OutgoingMessageDetails{}}
		} else {
			item.DirectionalDetails = &archivepb.ChatItem_Incoming{Incoming: &archivepb.ChatItem_IncomingMessageDetails{DateReceived: sent + 5}}
		}
		return &archivepb.Frame{Item: &archivepb.Frame_ChatItem{ChatItem: item}}
	}
	aci := func(b byte) []byte { return append(make([]byte, 15), b) }

	frames := []*archivepb.Frame{
		{Item: &archivepb.Frame_Account{Account: &archivepb.AccountData{GivenName: "Ich"}}},
		recipient(&archivepb.Recipient{Id: self, Destination: &archivepb.Recipient_Self{Self: &archivepb.Self{}}}),
		recipient(&archivepb.Recipient{Id: mara, Destination: &archivepb.Recipient_Contact{Contact: &archivepb.Contact{
			Aci: aci(2), E164: proto.Uint64(491700000002), SystemGivenName: "Mara", SystemFamilyName: "Beispiel", ProfileGivenName: proto.String("mara")}}}),
		recipient(&archivepb.Recipient{Id: jonas, Destination: &archivepb.Recipient_Contact{Contact: &archivepb.Contact{
			Aci: aci(3), ProfileGivenName: proto.String("Jonas")}}}),
		recipient(&archivepb.Recipient{Id: group, Destination: &archivepb.Recipient_Group{Group: &archivepb.Group{
			MasterKey: []byte("0123456789abcdef0123456789abcdef"),
			Snapshot: &archivepb.Group_GroupSnapshot{Title: &archivepb.Group_GroupAttributeBlob{
				Content: &archivepb.Group_GroupAttributeBlob_Title{Title: "Kletterhalle"}}}}}}),
		chat(direct, mara),
		chat(groupChat, group),
		message(direct, mara, 1000, false, "Mittag?"),
		message(direct, self, 2000, true, "Ja"),
		message(groupChat, jonas, 3000, false, "Wer kommt klettern?"),
		// No text, an unknown chat and an item without content: stored without body, skipped, skipped.
		{Item: &archivepb.Frame_ChatItem{ChatItem: &archivepb.ChatItem{ChatId: direct, AuthorId: mara, DateSent: 3500,
			Item: &archivepb.ChatItem_StickerMessage{StickerMessage: &archivepb.StickerMessage{}}}}},
		message(999, mara, 3600, false, "verwaist"),
		{Item: &archivepb.Frame_ChatItem{ChatItem: &archivepb.ChatItem{ChatId: direct, AuthorId: mara, DateSent: 3700}}},
	}
	if extra {
		frames = append(frames, message(groupChat, self, 4000, true, "Bin dabei"))
	}
	return frames
}

func exportArchive(t *testing.T, db string, offset uint64, extra bool) (int64, error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "signal-backup-2026-12-01-08-00-00")
	if err := archive.Write(dir, archiveKey, &archivepb.BackupInfo{Version: 1}, archiveFrames(offset, extra)); err != nil {
		t.Fatal(err)
	}
	r, err := archive.Open(dir, archiveKey)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	return ExportArchive(r, db)
}

func column(t *testing.T, file, query string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestExportArchive(t *testing.T) {
	db := filepath.Join(t.TempDir(), filenameDB)
	if added, err := exportArchive(t, db, 0, false); err != nil || added != 4 {
		t.Fatalf("first export: %d messages, %v", added, err)
	}
	want := "Mara Beispiel|Mara Beispiel|Mittag?\nMara Beispiel|me|Ja\nKletterhalle|Jonas|Wer kommt klettern?"
	if got := strings.Join(column(t, db, diaryQuery), "\n"); got != want {
		t.Errorf("messages:\n%s\nwant:\n%s", got, want)
	}
	if got := column(t, db, "SELECT kind || ':' || type FROM message ORDER BY date_sent"); strings.Join(got, " ") != "standardMessage:20 standardMessage:23 standardMessage:20 stickerMessage:0" {
		t.Errorf("kinds: %v", got)
	}
	if got := column(t, db, "SELECT key FROM recipient WHERE type IN ('contact', 'self') ORDER BY _id"); strings.Join(got, " ") !=
		"self aci:00000000-0000-0000-0000-000000000002 aci:00000000-0000-0000-0000-000000000003" {
		t.Errorf("keys: %v", got)
	}
	if got := column(t, db, "SELECT key FROM recipient WHERE key LIKE '%0123456789abcdef%'"); len(got) != 0 {
		t.Error("group master key stored in the database")
	}

	// A later backup with other ids: nothing twice, the new message is added.
	if added, err := exportArchive(t, db, 100, true); err != nil || added != 1 {
		t.Fatalf("second export: %d messages, %v", added, err)
	}
	if got := column(t, db, "SELECT (SELECT count(*) FROM recipient) || ' ' || (SELECT count(*) FROM thread) || ' ' || (SELECT count(*) FROM groups) || ' ' || (SELECT count(*) FROM message)"); got[0] != "4 2 1 5" {
		t.Errorf("rows after second export: %v", got)
	}
	if got := column(t, db, diaryQuery); len(got) != 4 || got[3] != "Kletterhalle|me|Bin dabei" {
		t.Errorf("messages after second export: %v", got)
	}
}

// A database exported from a .backup file has the Android schema and must not be mixed.
func TestExportArchiveRejectsOldDatabase(t *testing.T) {
	db := filepath.Join(t.TempDir(), filenameDB)
	e, err := openDB(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.exec("recipient", "CREATE TABLE recipient (_id INTEGER PRIMARY KEY, e164 TEXT)", nil); err != nil {
		t.Fatal(err)
	}
	if err := e.close(false); err != nil {
		t.Fatal(err)
	}
	if _, err := exportArchive(t, db, 0, false); err == nil || !strings.Contains(err.Error(), "different schema") {
		t.Errorf("old database accepted: %v", err)
	}
	if got := column(t, db, "SELECT count(*) FROM sqlite_master"); got[0] != "1" {
		t.Errorf("old database changed: %v", got)
	}
}
