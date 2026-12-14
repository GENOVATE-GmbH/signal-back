package cmd

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/urfave/cli"

	"github.com/GENOVATE-GmbH/signal-back/archive"
	"github.com/GENOVATE-GmbH/signal-back/archivepb"
)

// Tables written for a folder backup. That format carries no SQL, so the tables are built
// here; names follow the Android database where it has the same thing.
//
// Ids in the backup are only valid within one backup. Rows are therefore recognised by
// what they describe (recipient.key, one thread per recipient, a message by chat, author,
// time and kind), which lets a newer backup be added to the same database.
const archiveSchema = `
CREATE TABLE IF NOT EXISTS recipient (
	_id INTEGER PRIMARY KEY,
	key TEXT NOT NULL UNIQUE,
	type TEXT NOT NULL,
	aci TEXT,
	pni TEXT,
	e164 TEXT,
	username TEXT,
	system_joined_name TEXT,
	profile_joined_name TEXT,
	nickname_joined_name TEXT,
	blocked INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS groups (
	_id INTEGER PRIMARY KEY,
	recipient_id INTEGER NOT NULL UNIQUE REFERENCES recipient (_id),
	title TEXT,
	description TEXT
);
CREATE TABLE IF NOT EXISTS thread (
	_id INTEGER PRIMARY KEY,
	recipient_id INTEGER NOT NULL UNIQUE REFERENCES recipient (_id),
	archived INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS message (
	_id INTEGER PRIMARY KEY,
	thread_id INTEGER NOT NULL REFERENCES thread (_id),
	from_recipient_id INTEGER NOT NULL REFERENCES recipient (_id),
	date_sent INTEGER NOT NULL,
	date_received INTEGER,
	type INTEGER NOT NULL,
	kind TEXT NOT NULL,
	body TEXT,
	UNIQUE (thread_id, from_recipient_id, date_sent, kind)
);
CREATE INDEX IF NOT EXISTS message_date_sent_index ON message (date_sent);`

// Values of message.type: the base types of the Android database, so that queries written
// for an export of the old backup format tell incoming from outgoing here too.
const (
	typeOther    = 0
	typeIncoming = 20
	typeOutgoing = 23
)

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// extractArchive fulfils `extract` for a folder backup (recovery key instead of password).
func extractArchive(c *cli.Context) error {
	setupLogging(c)
	key, err := readPassword(c, "Recovery key: ")
	if err != nil {
		return wrap(err, "unable to read recovery key")
	}
	r, err := archive.Open(c.Args().Get(0), key)
	if err != nil {
		return wrap(err, "failed to open backup folder")
	}
	defer r.Close()

	base := c.String("outdir")
	if base != "" {
		if err := os.MkdirAll(base, 0700); err != nil {
			return wrap(err, "unable to create output directory")
		}
	}
	added, err := ExportArchive(r, filepath.Join(base, filenameDB))
	if err != nil {
		return wrap(err, "failed to extract")
	}
	fmt.Printf("%d new messages in %s (attachments are not extracted from folder backups)\n", added, filepath.Join(base, filenameDB))
	return nil
}

// ExportArchive adds the contacts, groups, chats and messages of a folder backup to the
// SQLite database fileName and returns the number of messages that were not in it yet.
func ExportArchive(r *archive.Reader, fileName string) (added int64, err error) {
	db, err := openDB(fileName)
	if err != nil {
		return 0, err
	}
	defer func() {
		if closeErr := db.close(err != nil); err == nil {
			err = closeErr
		}
	}()

	var foreign bool
	if err := db.tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE name = 'recipient')
		AND NOT EXISTS (SELECT 1 FROM pragma_table_info('recipient') WHERE name = 'key')`).Scan(&foreign); err != nil {
		return 0, wrap(err, "inspect database")
	}
	if foreign {
		return 0, errors.New("the existing database was exported from a .backup file and has a different schema; export into a new folder")
	}
	if _, err := db.tx.Exec(archiveSchema); err != nil {
		return 0, wrap(err, "create tables")
	}

	e := archiveExport{tx: db.tx, recipients: make(map[uint64]int64), threads: make(map[uint64]int64)}
	for {
		frame, err := r.Frame()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		switch {
		case frame.GetAccount() != nil:
			e.selfName = joinName(frame.GetAccount().GetGivenName(), frame.GetAccount().GetFamilyName())
		case frame.GetRecipient() != nil:
			err = e.recipient(frame.GetRecipient())
		case frame.GetChat() != nil:
			err = e.chat(frame.GetChat())
		case frame.GetChatItem() != nil:
			err = e.chatItem(frame.GetChatItem())
		}
		if err != nil {
			return 0, err
		}
	}
	if e.skipped > 0 {
		log.Printf("%d frames referred to an unknown chat or recipient and were skipped", e.skipped)
	}
	return e.added, nil
}

type archiveExport struct {
	tx         *sql.Tx
	selfName   string
	recipients map[uint64]int64 // id in the backup -> recipient._id
	threads    map[uint64]int64 // id in the backup -> thread._id
	added      int64
	skipped    int
}

// insert adds a row unless one with the same key exists, and returns the _id of the row that is there.
func (e *archiveExport) insert(insert string, args []any, find string, key ...any) (id int64, isNew bool, err error) {
	res, err := e.tx.Exec(insert, args...)
	if err != nil {
		return 0, false, wrap(err, insert)
	}
	n, _ := res.RowsAffected()
	err = e.tx.QueryRow(find, key...).Scan(&id)
	return id, n > 0, wrap(err, find)
}

func (e *archiveExport) recipient(r *archivepb.Recipient) error {
	var (
		key, typ                         string
		aci, pni, e164, username         any
		system, profile, nickname, title any
		description                      any
		blocked                          bool
	)
	switch {
	case r.GetContact() != nil:
		c := r.GetContact()
		typ = "contact"
		switch {
		case len(c.GetAci()) == 16:
			key = "aci:" + uuid(c.GetAci())
		case len(c.GetPni()) == 16:
			key = "pni:" + uuid(c.GetPni())
		case c.E164 != nil:
			key = fmt.Sprintf("e164:+%d", c.GetE164())
		case c.GetUsername() != "":
			key = "username:" + c.GetUsername()
		}
		if len(c.GetAci()) == 16 {
			aci = uuid(c.GetAci())
		}
		if len(c.GetPni()) == 16 {
			pni = uuid(c.GetPni())
		}
		if c.E164 != nil {
			e164 = fmt.Sprintf("+%d", c.GetE164())
		}
		username = text(c.GetUsername())
		system = text(joinName(c.GetSystemGivenName(), c.GetSystemFamilyName()))
		profile = text(joinName(c.GetProfileGivenName(), c.GetProfileFamilyName()))
		nickname = text(joinName(c.GetNickname().GetGiven(), c.GetNickname().GetFamily()))
		blocked = c.GetBlocked()
	case r.GetGroup() != nil:
		g := r.GetGroup()
		typ = "group"
		// The master key gives access to the group: store a fingerprint, not the key.
		key = fmt.Sprintf("group:%x", sha256.Sum256(g.GetMasterKey()))
		title = text(g.GetSnapshot().GetTitle().GetTitle())
		description = text(g.GetSnapshot().GetDescription().GetDescriptionText())
		blocked = g.GetBlocked()
	case r.GetSelf() != nil:
		key, typ, profile = "self", "self", text(e.selfName)
	case r.GetReleaseNotes() != nil:
		key, typ, profile = "release-notes", "release-notes", "Signal"
	case r.GetDistributionList() != nil:
		typ = "distribution-list"
		key = fmt.Sprintf("distribution-list:%x", r.GetDistributionList().GetDistributionId())
		profile = text(r.GetDistributionList().GetDistributionList().GetName())
	case r.GetCallLink() != nil:
		typ = "call-link"
		key = fmt.Sprintf("call-link:%x", sha256.Sum256(r.GetCallLink().GetRootKey()))
		profile = text(r.GetCallLink().GetName())
	default:
		typ = "other"
	}
	if key == "" {
		// Nothing to recognise it by in a later backup.
		key = fmt.Sprintf("%s:%x:%d", typ, sha256.Sum256(fmt.Append(nil, r)), r.GetId())
	}

	id, _, err := e.insert(`INSERT OR IGNORE INTO recipient
		(key, type, aci, pni, e164, username, system_joined_name, profile_joined_name, nickname_joined_name, blocked)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		[]any{key, typ, aci, pni, e164, username, system, profile, nickname, blocked},
		"SELECT _id FROM recipient WHERE key = ?", key)
	if err != nil {
		return err
	}
	e.recipients[r.GetId()] = id
	if typ == "group" {
		_, _, err = e.insert("INSERT OR IGNORE INTO groups (recipient_id, title, description) VALUES (?,?,?)",
			[]any{id, title, description}, "SELECT _id FROM groups WHERE recipient_id = ?", id)
	}
	return err
}

func (e *archiveExport) chat(c *archivepb.Chat) error {
	recipient, ok := e.recipients[c.GetRecipientId()]
	if !ok {
		e.skipped++
		return nil
	}
	id, _, err := e.insert("INSERT OR IGNORE INTO thread (recipient_id, archived) VALUES (?,?)",
		[]any{recipient, c.GetArchived()}, "SELECT _id FROM thread WHERE recipient_id = ?", recipient)
	e.threads[c.GetId()] = id
	return err
}

func (e *archiveExport) chatItem(m *archivepb.ChatItem) error {
	thread, known := e.threads[m.GetChatId()]
	author, ok := e.recipients[m.GetAuthorId()]
	// The oneof that says what the item is; unset means "skip" by the format's rules.
	item := m.ProtoReflect().WhichOneof(m.ProtoReflect().Descriptor().Oneofs().ByName("item"))
	if !known || !ok || item == nil {
		e.skipped++
		return nil
	}
	typ, received := typeOther, any(nil)
	switch {
	case m.GetOutgoing() != nil:
		typ, received = typeOutgoing, int64(m.GetOutgoing().GetDateReceived())
	case m.GetIncoming() != nil:
		typ, received = typeIncoming, int64(m.GetIncoming().GetDateReceived())
	}
	res, err := e.tx.Exec(`INSERT OR IGNORE INTO message (thread_id, from_recipient_id, date_sent, date_received, type, kind, body)
		VALUES (?,?,?,?,?,?,?)`, thread, author, int64(m.GetDateSent()), received, typ, string(item.Name()),
		text(m.GetStandardMessage().GetText().GetBody()))
	if err != nil {
		return wrap(err, "insert message")
	}
	n, _ := res.RowsAffected()
	e.added += n
	return nil
}

// text returns NULL for an empty string.
func text(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func joinName(given, family string) string {
	return strings.TrimSpace(given + " " + family)
}

func uuid(b []byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
