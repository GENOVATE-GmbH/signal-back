## 0.4

### 0.4.0 (2026-12-14)

- Added:
  - `extract` reads the newer folder backup (`SignalBackups` with `signal-backup-...` snapshots, written by
    Signal Android, iOS and Desktop) with the 64-character recovery key and writes contacts, groups, chats and
    messages to `signal.db`. A later snapshot adds only what is new. Attachments are not extracted
  - Packages `archive` (reader, and a writer for test data) and `archivepb` (schema from libsignal)
- Not tested with a real backup yet, only with generated ones and libsignal's key vectors

## 0.3

### 0.3.2 (2026-12-14)

- Fixed:
  - `task install` no longer runs a redundant `brew upgrade` (warning "already installed")
  - Formula passed `-s -w` to the linker twice

### 0.3.1 (2026-12-14)

- Added:
  - Homebrew formula (`Formula/signal-back.rb`) and `task install`. No change to the program

### 0.3.0 (2026-12-13)

Fork at github.com/GENOVATE-GmbH/signal-back, based on sean-gugler/signal-back 0.2.1.

- Changed:
  - Module path is `github.com/GENOVATE-GmbH/signal-back`; the nested `signal` module is gone (one module)
  - `extract` no longer deletes an existing `signal.db`: tables, indexes and rows that are already in it are
    skipped, new rows are added. A table layout that differs from the existing database is an error.
    The export runs in one transaction; a failed run leaves an existing database unchanged
  - A panic during extraction is returned as an error instead of being logged and ignored
  - License of the fork is AGPL-3.0-only; the original Apache-2.0 text is kept in LICENSE-APACHE
- Added:
  - `types.Writer` to create encrypted backup files for tests
  - `types.ErrDecrypt` for wrong passwords and corrupt files
  - Tests for decryption (including a key check against the 0.2.1 code), damaged files and `extract`
- Security:
  - `extract`: profile names of contacts and sticker pack ids were used unescaped as file and folder names,
    so a crafted name could write files outside the output folder (path traversal). All names from the backup
    are now escaped to a single path element
  - Exported files, folders and `signal.db` are created readable by the owner only (were 0777/0755/0644)
- Fixed:
  - Truncated or corrupt files could panic or allocate up to 4 GB; read and decode errors were ignored
  - Attachments: a short read was fed into the MAC with stale bytes
- Modernised:
  - Go 1.27, current dependencies; `crypto/hkdf`, `errors`, `os`/`io`, `golang.org/x/term` instead of
    `x/crypto`, `pkg/errors`, `ioutil`, `ssh/terminal`
  - `signal/Backups.pb.go` regenerated with protoc-gen-go 1.36 (`google.golang.org/protobuf`)
  - Removed `.travis.yml` and `build_all.sh` (dep, 386 builds); `Taskfile.yml` instead

## 0.1

### 0.1.6

- Added:
  - `check` command to verify backup integrity
  - raw export option
  - better debugging output

### 0.1.5

- Bugfixes:
  - Password prompt no longer prints to output files ([#13](https://github.com/xeals/signal-back/issues/13))

### 0.1.4

- Bugfixes:
  - Added metadata to some attachments

### 0.1.3

- Handle errors in XML instead of panicking
- Bugfixes:
  - Forced SMS are now considered normal SMS

### 0.1.2

- Add MMS support to CSV export
- Bugfixes:
  - CSV: empty parameters are no longer excluded from the export and are empty columns

### 0.1.1

- Support additional messaging protocols

### 0.1.0

- Initial release
