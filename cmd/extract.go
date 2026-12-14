// Modified 2026 for the fork github.com/GENOVATE-GmbH/signal-back, see CHANGELOG.md and NOTICE.

package cmd

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/GENOVATE-GmbH/signal-back/signal"
	"github.com/GENOVATE-GmbH/signal-back/types"
	"github.com/h2non/filetype"
	filetype_types "github.com/h2non/filetype/types"
	"github.com/urfave/cli"
)

var filenameDB = "signal.db"
var FolderAttachment = "Attachments"
var FolderAvatar = "Avatars"
var FolderSticker = "Stickers"
var FolderSettings = "Settings"
var stickerInfoFilename = "pack_info.json"

// Extract fulfils the `extract` subcommand.
var Extract = cli.Command{
	Name:  "extract",
	Usage: "Decrypt contents into individual files",
	Description: "Decrypt the backup and extract all files inside it.\n\n" +
		"BACKUP is a .backup file with its 30-digit password, or a backup folder\n" +
		"(SignalBackups or a signal-backup-... snapshot inside it) with the 64-character\n" +
		"recovery key. From a folder only signal.db is written: contacts, groups, chats\n" +
		"and messages, no attachments.",
	CustomHelpTemplate: SubcommandHelp,
	ArgsUsage:          "BACKUP",
	Flags: append([]cli.Flag{
		&cli.StringFlag{
			Name:  "outdir, o",
			Usage: "output files to `DIRECTORY` (default current directory)",
		},
		&cli.BoolFlag{
			Name:  "attachments",
			Usage: "Skip extracting attachments",
		},
		&cli.BoolFlag{
			Name:  "avatars",
			Usage: "Skip extracting avatars",
		},
		&cli.BoolFlag{
			Name:  "stickers",
			Usage: "Skip extracting stickers",
		},
		&cli.BoolFlag{
			Name:  "settings",
			Usage: "Skip extracting settings",
		},
		&cli.BoolFlag{
			Name:  "database",
			Usage: "Skip extracting database",
		},
	}, coreFlags...),
	Action: func(c *cli.Context) error {
		// A folder is the newer backup format ("SignalBackups") with its recovery key.
		if isDir(c.Args().Get(0)) {
			return extractArchive(c)
		}
		bf, err := setup(c)
		if err != nil {
			return err
		}

		basePath := c.String("outdir")

		if basePath != "" {
			if err := os.MkdirAll(basePath, 0700); err != nil {
				return wrap(err, "unable to create output directory")
			}
		}
		if !c.Bool("attachments") {
			if err := os.MkdirAll(filepath.Join(basePath, FolderAttachment), 0700); err != nil {
				return wrap(err, "unable to create attachment directory")
			}
		}
		if !c.Bool("avatars") {
			if err := os.MkdirAll(filepath.Join(basePath, FolderAvatar), 0700); err != nil {
				return wrap(err, "unable to create avatar directory")
			}
		}
		if !c.Bool("stickers") {
			if err := os.MkdirAll(filepath.Join(basePath, FolderSticker), 0700); err != nil {
				return wrap(err, "unable to create sticker directory")
			}
		}
		if !c.Bool("settings") {
			if err := os.MkdirAll(filepath.Join(basePath, FolderSettings), 0700); err != nil {
				return wrap(err, "unable to create settings directory")
			}
		}
		if err = ExtractFiles(bf, c, basePath); err != nil {
			return wrap(err, "failed to extract")
		}

		return nil
	},
}

type attachmentInfo struct {
	msg  int64
	mime *string
	size int64
	name *string
	time int64
}

type attachmentFile struct {
	time int64
	path string
}

type avatarInfo struct {
	DisplayName *string
	ProfileName *string
	fetchTime   int64
}

type stickerInfo struct {
	Pack_id    string
	Title      string
	Author     string
	size       int64
	sticker_id int64
	cover      bool
}

// exportDB is the SQLite database that extract writes. An existing file is
// kept: tables, indexes and rows that are already in it are skipped, so a
// newer backup can be exported into the same file.
//
// Everything runs in one transaction. That is as fast as switching the journal
// off, and an aborted run leaves an existing database as it was.
type exportDB struct {
	db   *sql.DB
	tx   *sql.Tx
	skip map[string]bool // tables whose rows cannot be told apart and that already have content
}

func openDB(fileName string) (*exportDB, error) {
	log.Printf("Begin decrypt into %s", fileName)

	// SQLite would create the file readable for everyone.
	if file, err := os.OpenFile(fileName, os.O_CREATE|os.O_WRONLY, 0600); err != nil {
		return nil, wrap(err, "cannot create database file")
	} else {
		file.Close()
	}
	db, err := sql.Open("sqlite", fileName)
	if err != nil {
		return nil, wrap(err, "cannot open database file")
	}
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		return nil, wrap(err, "cannot open database file")
	}
	return &exportDB{db: db, tx: tx, skip: make(map[string]bool)}, nil
}

var createStatement = regexp.MustCompile(`^CREATE (TABLE|UNIQUE INDEX|INDEX|TRIGGER|VIEW|VIRTUAL TABLE) (IF NOT EXISTS )?`)

// exec runs one statement of the backup, skipping what the database already has.
func (e *exportDB) exec(table, stmt string, param []any) error {
	switch {
	case strings.HasPrefix(stmt, "CREATE TABLE "):
		var existing string
		err := e.tx.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&existing)
		if err == nil {
			if createStatement.ReplaceAllString(existing, "") != createStatement.ReplaceAllString(stmt, "") {
				return fmt.Errorf("table `%s` in the existing database has a different schema (backup of another Signal version?); export into a new folder", table)
			}
			// Rows have no key to recognise them by: keep what is there and add nothing.
			var keyed, filled bool
			if err := e.tx.QueryRow("SELECT EXISTS (SELECT 1 FROM pragma_table_info(?) WHERE pk > 0) OR EXISTS (SELECT 1 FROM pragma_index_list(?) WHERE \"unique\")", table, table).Scan(&keyed); err != nil {
				return wrap(err, "inspect table "+table)
			}
			if err := e.tx.QueryRow(fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %q)", table)).Scan(&filled); err != nil {
				return wrap(err, "inspect table "+table)
			}
			if !keyed && filled {
				log.Printf("Table `%s` has content and no key, skipping its rows", table)
				e.skip[table] = true
			}
			return nil
		} else if err != sql.ErrNoRows {
			return wrap(err, "inspect table "+table)
		}
	case strings.HasPrefix(stmt, "CREATE "):
		if m := createStatement.FindStringSubmatch(stmt); m != nil && m[2] == "" {
			stmt = "CREATE " + m[1] + " IF NOT EXISTS " + stmt[len(m[0]):]
		}
	case strings.HasPrefix(stmt, "INSERT INTO "):
		if e.skip[table] {
			return nil
		}
		// Rows whose key is already in the database are skipped.
		stmt = "INSERT OR IGNORE INTO " + strings.TrimPrefix(stmt, "INSERT INTO ")
	}
	if _, err := e.tx.Exec(stmt, param...); err != nil {
		return wrap(err, fmt.Sprintf("%s\n%v\nSQL Exec", stmt, param))
	}
	return nil
}

// close commits if the extraction succeeded and rolls back otherwise.
func (e *exportDB) close(failed bool) error {
	defer e.db.Close()
	if failed {
		return e.tx.Rollback()
	}
	return wrap(e.tx.Commit(), "commit database")
}

// ExtractFiles consumes all decrypted data from the backup file and
// dispatches it to an appropriate location.
func ExtractFiles(bf *types.BackupFile, c *cli.Context, base string) (err error) {
	defer bf.Close()

	var db *exportDB
	if !c.Bool("database") {
		db, err = openDB(filepath.Join(base, filenameDB))
		if err != nil {
			return err
		}
	}
	// Runs before bf.Close; a panic counts as failure and is reported as an error.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panicked during extraction: %v", r)
		}
		if db != nil {
			if closeErr := db.close(err != nil); err == nil {
				err = closeErr
			}
		}
	}()

	var (
		schema_stmt = make(map[string]string)
		schema      = make(map[string]*types.Schema)
		section     = make(map[string]bool)
		attachments = make(map[int64]attachmentInfo)
		timestamp   = make(map[int64][]attachmentFile)
		avatars     = make(map[string]avatarInfo)
		stickers    = make(map[int64]stickerInfo)
		prefs       = make(map[string]map[string]any)
	)
	var (
		debug_table       string
		field_DisplayName string
		field_ProfileName string
		field_MessageDate string
	)

	fns := types.ConsumeFuncs{
		StatementFunc: func(s *signal.SqlStatement) error {
			defer func() {
				if r := recover(); r != nil {
					fmt.Println(schema_stmt[debug_table])
					fmt.Println(*s.Statement)
					fmt.Println(s.Parameters)
					panic(r)
				}
			}()

			stmt := s.GetStatement()
			param := make([]any, len(s.Parameters))
			table := ""

			if strings.HasPrefix(stmt, "CREATE TABLE ") {
				a := strings.SplitN(stmt, " ", 4)
				table = types.Unwrap(a[2], `""`)

				if strings.HasPrefix(table, "sqlite_") {
					if !c.Bool("database") {
						log.Printf("*** Skipping RESERVED table name %s", table)
					}
					return nil
				}
				sch := types.NewSchema(a[3])
				schema[table] = sch
				schema_stmt[table] = stmt

				// Some column names have changed between Signal releases
				target := ""
				switch table {
				case "recipient":
					field_DisplayName = findColumn(sch, []string{
						"system_display_name",
						"system_joined_name",
					})
					if field_DisplayName == "" {
						target = "avatar.DisplayName"
					}

					field_ProfileName = findColumn(sch, []string{
						"signal_profile_name",
						"profile_joined_name",
					})
					if field_ProfileName == "" {
						target = "avatar.ProfileName"
					}
				case "message", "mms":
					field_MessageDate = findColumn(sch, []string{
						"date_sent",
						"date",
					})
					if field_MessageDate == "" {
						target = "attachment.Timestamp"
					}
				}
				if target != "" {
					return fmt.Errorf("no suitable column in `%s` for %s", table, target)
				}

			} else if strings.HasPrefix(stmt, "INSERT INTO ") {
				a := strings.SplitN(stmt, " ", 4)
				table = types.Unwrap(a[2], `""`)

				if !c.Bool("database") {
					// Log each new section to give a sense of progress
					if _, found := section[table]; !found {
						section[table] = true
						log.Printf("Populating table `%s` ...", table)
					}
				}

				sch := schema[table]
				ps := s.GetParameters()
				switch table {
				case "attachment":
					id := *sch.Field(ps, "_id").(*int64)
					attachments[id] = attachmentInfo{
						msg:  *sch.Field(ps, "message_id").(*int64),
						mime: sch.Field(ps, "content_type").(*string),
						size: *sch.Field(ps, "data_size").(*int64),
						name: sch.Field(ps, "file_name").(*string),
						time: *sch.Field(ps, "upload_timestamp").(*int64),
					}

				case "part":
					id := *sch.Field(ps, "unique_id").(*int64)
					time := *sch.Field(ps, "upload_timestamp").(*int64)
					if time > id || time == 0 {
						time = id
					}
					attachments[id] = attachmentInfo{
						msg:  *sch.Field(ps, "mid").(*int64),
						mime: sch.Field(ps, "ct").(*string),
						size: *sch.Field(ps, "data_size").(*int64),
						name: sch.Field(ps, "file_name").(*string),
						time: time,
					}

				case "recipient":
					n_id := *sch.Field(ps, "_id").(*int64)
					s_id := fmt.Sprintf("%d", n_id)
					avatars[s_id] = avatarInfo{
						DisplayName: sch.Field(ps, field_DisplayName).(*string),
						ProfileName: sch.Field(ps, field_ProfileName).(*string),
						fetchTime:   *sch.Field(ps, "last_profile_fetch").(*int64),
					}

				case "sticker":
					id := *sch.Field(ps, "_id").(*int64)
					stickers[id] = stickerInfo{
						Pack_id:    *sch.Field(ps, "pack_id").(*string),
						Title:      *sch.Field(ps, "pack_title").(*string),
						Author:     *sch.Field(ps, "pack_author").(*string),
						size:       *sch.Field(ps, "file_length").(*int64),
						sticker_id: *sch.Field(ps, "sticker_id").(*int64),
						cover:      (*sch.Field(ps, "cover").(*int64) != 0),
					}

				case "message", "mms":
					id := *sch.Field(ps, "_id").(*int64)
					rcv := *sch.Field(ps, "date_received").(*int64)
					time := *sch.Field(ps, field_MessageDate).(*int64)
					for _, info := range timestamp[id] {
						if time > info.time && info.time != 0 {
							time = info.time
						}
						if time > rcv {
							time = rcv
						}
						if err := setFileTimestamp(info.path, time); err != nil {
							return err
						}
					}
				}

				// db.Exec cannot know which member of Parameter struct to use
				// so we convert from a uniform array of polymorphic struct
				// into a generic array of concrete types
				param = sch.RowValues(s.Parameters)
			}

			if !c.Bool("database") {
				return db.exec(table, stmt, param)
			}

			return nil
		},
	}

	if !c.Bool("attachments") {
		fns.AttachmentFunc = func(a *signal.Attachment) error {
			id := int64(a.GetRowId())
			if a.AttachmentId != nil {
				id = int64(*a.AttachmentId)
			}
			info, hasInfo := attachments[id]

			fileName := fmt.Sprintf("%06d", id)
			mime := ""
			time := int64(0)

			if !hasInfo {
				log.Printf("attachment `%v` has no associated SQL entry", id)
			} else {
				if info.size != int64(a.GetLength()) {
					log.Printf("attachment length (%d) mismatches SQL entry.size (%d)", a.GetLength(), info.size)
				}
				if info.name != nil {
					fileName += "." + *info.name
				}
				if info.mime == nil {
					log.Printf("file `%v` has no declared MIME type", id)
				} else {
					mime = *info.mime
				}
				time = info.time
			}

			safeFileName := escapeFileName(fileName)
			pathName := filepath.Join(base, FolderAttachment, safeFileName)
			if err := writeAttachment(pathName, a.GetLength(), bf); err != nil {
				return wrap(err, "attachment")
			} else if newName, err := fixFileExtension(pathName, mime); err != nil {
				return wrap(err, "attachment")
			} else {
				timestamp[info.msg] = append(timestamp[info.msg], attachmentFile{time, newName})
			}
			return nil
		}
	}
	if !c.Bool("avatars") {
		fns.AvatarFunc = func(a *signal.Avatar) error {
			id := *a.RecipientId
			info, hasInfo := avatars[id]

			fileName := fmt.Sprintf("%v", id)
			mtime := int64(0)

			if !hasInfo {
				log.Printf("avatar `%v` has no associated SQL entry", id)
			} else {
				if info.DisplayName != nil {
					fileName += fmt.Sprintf(" (%s)", *info.DisplayName)
				} else if info.ProfileName != nil {
					fileName += fmt.Sprintf(" (%s)", *info.ProfileName)
				}
				mtime = info.fetchTime
			}

			// Profile names are chosen by the contact: never let them leave the folder.
			pathName := filepath.Join(base, FolderAvatar, escapeFileName(fileName))
			if err := writeAttachment(pathName, a.GetLength(), bf); err != nil {
				return wrap(err, "avatar")
			} else if newName, err := fixFileExtension(pathName, ""); err != nil {
				return wrap(err, "avatar")
			} else if err := setFileTimestamp(newName, mtime); err != nil {
				return wrap(err, "avatar")
			}
			return nil
		}
	}
	if !c.Bool("stickers") {
		fns.StickerFunc = func(a *signal.Sticker) error {
			id := int64(*a.RowId)
			info, hasInfo := stickers[id]

			fileName := fmt.Sprintf("%v", id)
			packPath := filepath.Join(base, FolderSticker)

			if !hasInfo {
				log.Printf("sticker `%v` has no associated SQL entry", id)
			} else {
				if info.size != int64(a.GetLength()) {
					log.Printf("sticker length (%d) mismatches SQL entry.size (%d)", a.GetLength(), info.size)
				}
				fileName = fmt.Sprintf("%d", info.sticker_id)

				packPath = filepath.Join(packPath, escapeFileName(info.Pack_id))
				if err := os.MkdirAll(packPath, 0700); err != nil {
					msg := fmt.Sprintf("unable to create sticker pack directory: %s", packPath)
					return wrap(err, msg)
				}

				infoPath := filepath.Join(packPath, stickerInfoFilename)
				if err := writeJson(infoPath, info); err != nil {
					return wrap(err, "sticker pack info")
				}
			}

			pathName := filepath.Join(packPath, fileName)
			if err := writeAttachment(pathName, a.GetLength(), bf); err != nil {
				return wrap(err, "sticker")
			} else if _, err := fixFileExtension(pathName, ""); err != nil {
				return wrap(err, "sticker")
			}
			return nil
		}
	}
	if !c.Bool("settings") {
		fns.PreferenceFunc = func(p *signal.SharedPreference) error {
			file := p.GetFile()
			m, exist := prefs[file]
			if !exist {
				m = make(map[string]any)
				prefs[file] = m
			}

			key := *p.Key
			if p.GetIsStringSetValue() {
				m[key] = p.GetStringSetValue()
			} else if p.BooleanValue != nil {
				m[key] = p.GetBooleanValue()
			} else {
				m[key] = p.Value
			}

			return nil
		}
		fns.KeyValueFunc = func(kv *signal.KeyValue) error {
			file := "signal"
			m, exist := prefs[file]
			if !exist {
				m = make(map[string]any)
				prefs[file] = m
			}

			key := *kv.Key
			if kv.BooleanValue != nil {
				m[key] = kv.GetBooleanValue()
			} else if kv.FloatValue != nil {
				m[key] = kv.GetFloatValue()
			} else if kv.IntegerValue != nil {
				m[key] = kv.GetIntegerValue()
			} else if kv.LongValue != nil {
				m[key] = kv.GetLongValue()
			} else if kv.StringValue != nil {
				m[key] = kv.GetStringValue()
			} else {
				m[key] = kv.BlobValue
			}

			return nil
		}
	}

	if err := bf.Consume(fns); err != nil {
		return err
	}

	for fileName, kv := range prefs {
		pathName := filepath.Join(base, FolderSettings, escapeFileName(fileName)+".json")
		if err := writeJson(pathName, kv); err != nil {
			return wrap(err, "settings")
		}
	}

	log.Println("Done!")

	return nil
}

func findColumn(sch *types.Schema, cols []string) string {
	for _, column := range cols {
		if sch.HasField(column) {
			return column
		}
	}
	return ""
}

func writeJson(pathName string, value any) error {
	data, err := json.MarshalIndent(value, "", "\t")
	if err != nil {
		return wrap(err, "json marshal error")
	}
	return writeFile(pathName, func(file io.Writer) error {
		_, err := file.Write(data)
		return err
	})
}

func writeAttachment(pathName string, length uint32, bf *types.BackupFile) error {
	return writeFile(pathName, func(file io.Writer) error {
		return bf.DecryptAttachment(length, file)
	})
}

func writeFile(pathName string, write func(w io.Writer) error) error {
	// Private data: readable by the owner only.
	file, err := os.OpenFile(pathName, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return wrap(err, "failed to create "+pathName)
	}
	defer file.Close()
	if err := write(file); err != nil {
		return wrap(err, "failed to write "+pathName)
	}
	if err = file.Close(); err != nil {
		return wrap(err, "failed to close "+pathName)
	}
	return nil
}

func setFileTimestamp(pathName string, milliseconds int64) error {
	if milliseconds != 0 {
		atime := time.UnixMilli(0) //leave unchanged
		mtime := time.UnixMilli(milliseconds)

		if err := os.Chtimes(pathName, atime, mtime); err != nil {
			msg := fmt.Sprintf("failed to change timestamp of %v to %v", pathName, milliseconds)
			return wrap(err, msg)
		}
	}
	return nil
}

// Convert illegal filename characters into url-style %XX substrings.
// The result is always a single path element: names come from the backup
// (attachment names, profile names of contacts, sticker pack ids) and must not
// be able to point outside the output folder.
func escapeFileName(fileName string) string {
	const illegal = `<>:"/\|?*`
	if fileName == "" || strings.Trim(fileName, ".") == "" {
		return strings.ReplaceAll(fileName, ".", "%2E") + "_"
	}
	s := ""
	for _, c := range fileName {
		if c < ' ' || strings.IndexRune(illegal, c) >= 0 {
			s += fmt.Sprintf("%%%02X", c)
		} else {
			s += string(c)
		}
	}
	return s
}

func fixFileExtension(pathName string, mimeType string) (string, error) {
	fileName := filepath.Base(pathName)

	// Set default extension by MIME type
	ext := ""
	if mimeType != "" {
		mimeExt, hasExt := GetExtension(mimeType)
		if hasExt {
			ext = mimeExt
		} else {
			log.Printf("mime type `%s` not recognised [%v]", mimeType, fileName)
		}
	}

	// Inspect the file data itself to detect proper extension
	if kind, err := filetype.MatchFile(pathName); err != nil {
		log.Println("MatchFile:", err.Error())
	} else {
		if kind != filetype.Unknown {
			if ext != "" && (kind.MIME.Value != mimeType || kind.Extension != ext) {
				log.Printf("detected file type: %s (.%s) [%v]", kind.MIME.Value, kind.Extension, fileName)
				log.Printf("mismatches declared type: %s (.%s)", mimeType, ext)
			}
			ext = kind.Extension
		} else {
			log.Printf("unable to detect file type [%v]", fileName)
			if ext != "" {
				log.Printf("using declared MIME type: %s (.%s)", mimeType, ext)
			} else if strings.HasPrefix(mimeType, "text/") {
				log.Printf("assuming contents are `text`")
			} else {
				log.Println("*** Please create a PR or issue if you think it have should been.")
				log.Printf("*** If you can provide details on the file `%v` as well, it would be appreciated", fileName)
			}
		}
	}

	// If existing extension is already correct, do not double-append
	givenExt := filepath.Ext(pathName)
	givenExt = strings.ToLower(givenExt)
	if givenExt == ".jpeg" {
		givenExt = ".jpg"
	}
	if givenExt == "."+ext {
		ext = ""
	}

	// Rename the file with proper extension
	newName := pathName
	if ext != "" {
		newName += "." + ext
		if err := os.Rename(pathName, newName); err != nil {
			return "", wrap(err, "change extension")
		}
	}
	return newName, nil
}

// No simple API like 'GetExtension(mime)' found in https://github.com/h2non/filetype
// This implementation is modeled after filetype.IsMIMESupported
func GetExtension(mime string) (string, bool) {
	found := false
	ext := ""

	filetype.Types.Range(func(k, v any) bool {
		kind := v.(filetype_types.Type)
		//assert k == kind.Extension
		if kind.MIME.Value == mime {
			ext = kind.Extension
			found = true
		}
		return !found //continue Range until found
	})

	return ext, found
}
