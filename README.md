# Notes about this fork

Fork of [sean-gugler/signal-back](https://github.com/sean-gugler/signal-back) v0.2.1, which is itself a fork of
[xeals/signal-back](https://github.com/xeals/signal-back). That fork was tested by its author against real Signal
backups made in 2022 and 2024. **This fork has only been tested with generated test backups so far, not with a
real one.**

What changed here (details in [CHANGELOG.md](CHANGELOG.md)):

- One Go module with its own path, current dependencies, standard library instead of `pkg/errors` and `x/crypto`,
  protobuf code regenerated for `google.golang.org/protobuf`.
- Truncated or damaged files and wrong passwords end in an error (`types.ErrDecrypt`) instead of a panic.
- `extract` keeps an existing `signal.db` and adds only what is missing, see [Extracting](#extracting).
- `extract` also reads the newer folder backup (`SignalBackups`, 64-character recovery key), see
  [Folder backups](#folder-backups).
- `types.Writer` creates encrypted backups for tests and mock data.
- Tests.

## Building

You need [Go](https://go.dev) 1.27 or newer and, for the tasks, [go-task](https://taskfile.dev).

    task test     # go vet and tests
    task build    # ./signal-back
    task install  # via Homebrew, builds the tagged version from GitHub (Formula/signal-back.rb)

## Use as a library

```go
bf, err := types.NewBackupFile("signal-2026-12-13-08-00-00.backup", password)
if err != nil { ... }
err = bf.Consume(types.ConsumeFuncs{
    StatementFunc: func(s *signal.SqlStatement) error {
        // s.GetStatement() is SQL such as "INSERT INTO message VALUES (?,?,...)", s.GetParameters() its values
        return nil
    },
})
```

Import `github.com/GENOVATE-GmbH/signal-back/types` and `github.com/GENOVATE-GmbH/signal-back/signal`.

Folder backups are read by `archive` (frames are `archivepb` messages):

```go
r, err := archive.Open("SignalBackups", recoveryKey) // or a signal-backup-... snapshot folder
if err != nil { ... }
defer r.Close()
for {
    frame, err := r.Frame() // io.EOF after the last one
    ...
}
```

## License

AGPL-3.0-only for this fork as a whole ([LICENSE](LICENSE)). The original work is Apache-2.0
([LICENSE-APACHE](LICENSE-APACHE)), see [NOTICE](NOTICE).

Below is the documentation from the upstream author xeals. Parts have been updated, others are outdated.

---


# signal-back

Since version 4.17.5, the Signal Android app encrypts its backup files. While these are undoubtedly a security benefit over unencrypted backups, they do present an issue in being read into other systems or simply by their owner.

`signal-back` can extract and format the contents of such backup files. You need to specify the file's password; `signal-back` makes no attempt to figure out the password itself.

# Usage

Either [build from source](#building-from-source) or download a [pre-built binary](https://github.com/sean-gugler/signal-back/releases) and put the executable somewhere you can find it.

```
Usage: signal-back COMMAND [OPTION...] BACKUPFILE

  --help, -h     show help
  --version, -v  print the version

Commands:
  analyse  Information about the backup file
  extract  Decrypt contents into individual files
  format   Export messages from a signal database
  help     Shows a list of commands or help for one command
```

Supported export formats are:
- XML: Viewable with a web browser
- CSV: Comma-Separated Value text file
- JSON: JavaScript Object Notation file

Use the `--help` option with any of the commands to see more information about that command.
```sh
signal-back analyze --help
```

# Password

The password you need to decrypt the content of the Signal backup file was shown to you by Signal when you enabled local backups [similar to this screenshot](https://user-images.githubusercontent.com/8427572/36796616-d9560ee6-1c9d-11e8-8440-99e7f5f2ee03.JPG). It consists of six groups of five digits.

The most secure way to provide the password to `signal-back` is to enter it in the interactive dialog such as `12345 12345 12345 12345 12345 12345`. Your entry will not be echoed to the console nor stored anywhere.

For convenience, if you prefer, you can also provide the password on the command line using `-p 12345 12345 12345 12345 12345 12345` or you can write it in a text file and pass it to signal-back using `-P password.txt`.

# Example usage

Download whichever binary suits your system from the [releases page](https://github.com/sean-gugler/signal-back/releases); Windows, Mac OS (`darwin`), or Linux, and 32-bit (`386`) or 64-bit (`amd64`). Checksums are provided to verify file integrity.

Find where you downloaded the file and open an interactive shell (Command Prompt, Terminal.app, gnome-terminal, etc.). Make sure your `signal-XXX.backup` file is in the same folder, or else specify the full path your backup file when running the program.

If you're on MacOS or Linux (where e.g., `OS` is `darwin` and `ARCH` is `amd64`) you may need to use `chmod` to make it possible to run the downloaded file:

```sh
chmod +x signal-back_OS_ARCH
```

In the examples below, the app will be referred to as simply `signal-back`. You should substitute the actual name of the binary you downloaded or built.

## Extracting

All messages are stored in a sqlite3 database file, `signal.db`. If that file already exists in the output folder, it is kept: tables and rows it already contains are skipped (rows are recognised by their key, existing rows are never overwritten), new ones are added. This way a newer backup can be exported into the same database. Tables without a key are only filled when they are empty. If the backup has a different table layout than the database (another Signal version), `extract` stops and leaves the database unchanged; export into a new folder then. Attachment files such as images, videos, and PDFs will be placed in a subfolder named `Attachments`.

```sh
signal-back extract -o folder signal-XXX.backup
```

Enter your 30-digit password at the prompt (with or without spaces, doesn't matter). Note that your password will not be echoed back to you for security purposes.

Everything will be extracted to the folder you specified. If you omitted the `-o` option, they'll be in the folder where you ran the command. Note that some attachments may have a `.unknown` extension; this is because `signal-back` might not be able to determine what type of files these are. Please report an issue on github if you encounter one of these.

### Folder backups

Signal Android, iOS and Desktop (8.30 and later) write local backups as a folder `SignalBackups` that holds
snapshots `signal-backup-YYYY-MM-DD-HH-MM-SS` and the media in `files`. They are protected by the 64-character
recovery key instead of a password.

```sh
signal-back extract -o folder path/to/SignalBackups
```

Give the `SignalBackups` folder (the newest snapshot is used) or one snapshot folder, and enter the recovery key
at the prompt, the way Signal shows it (spaces and capitals do not matter) or with `-P FILE`.

From a folder backup only `signal.db` is written, with the tables `recipient`, `groups`, `thread` and `message`
(column names follow the Android database where it has the same thing; `message.type` is 23 for outgoing, 20 for
incoming, 0 for anything else; `message.kind` says what the item is, `body` is set for text messages).
**Attachments, stickers, avatars and settings are not extracted.** A later snapshot can be exported into the
same `signal.db`: contacts, chats and messages that are already there are skipped. A database from a `.backup`
file has a different layout and cannot be mixed with one from a folder backup.

Backups downloaded from Signal's servers (they start with `SBACKUP`) cannot be decrypted offline.

The format was implemented from [libsignal](https://github.com/signalapp/libsignal) (key derivation, with its
test vectors), [Signal-Desktop](https://github.com/signalapp/Signal-Desktop) (local backup layout) and the
description in [slurdge/signal-backup-decrypt](https://github.com/slurdge/signal-backup-decrypt). The schema
`archivepb/backup.proto` is libsignal's `rust/message-backup/src/proto/backup.proto`.

## Formatting

Once you have extracted the database, you can convert its contents into other formats.

Change directory to where you extracted the database and attachments, then run the formatter.

```sh
cd folder
signal-back format -o messages.xml signal.db
```

### Viewing with a web browser

Find the XSL files in the `xsl` folder of this source repository. Copy them into the same folder as your new XML file.

NOTE: modern browsers will refuse to view the file locally with a `file://` protocol. They need to be served by an actual web server. If you have Python there is a very simple way to start a local server - BE CAREFUL about running this on a computer that is reachable from the Internet; you may be exposing yourself to security risks, for which I cannot be held responsible.

```sh
cd folder
python -m http.server 8000
```

You can then use a web browser on the same computer by visiting the special location 127.0.0.1:8000 and see all the messages in your Signal backup formatted for easy reading.

### Importing to SMS Backup & Restore

If your Signal backup file was created in 2022 or earlier, the XML file can also be imported by [Synctech SMS Backup & Restore](https://www.synctech.com.au/sms-backup-restore/). Newer backups have a revised format that is incompatible (see signalapp commit [e9d98b7](https://github.com/signalapp/Signal-Android/commit/e9d98b7d39ebf147de1138690cca270604cd793e)), and this tool does not attempt to convert it.

Make sure you use the `--embed-attachments` option if you want to include message attachments. This will take longer and result in a larger XML file.

```sh
signal-back format --embed-attachments -o backup.xml signal.db
```

Copy the `backup.xml` file to your phone and restore it using SMS Backup & Restore.

# Building from source

Building requires [Go](https://golang.org) and [dep](https://github.com/golang/dep). If you don't have one (or both) of these tools, instructions should be easy to find. After you've initialised everything:

```
$ git clone https://github.com/sean-gugler/signal-back $GOPATH/src/github.com/sean-gugler/signal-back
$ cd $GOPATH/src/github.com/sean-gugler/signal-back
$ dep ensure
$ go build .
```

You can also just use `go get github.com/sean-gugler/signal-back`, but I provide no guarantees on dependency compatibility.

# Todo list

- [ ] Code cleanup
  - [ ] make code legible for other people
- [x] Actual command line-ness
- [x] Formatting ideas and options
- [ ] User-friendliness in errors and stuff
- [ ] Faster XML display in web browser

# License

Licensed under the Apache License, Version 2.0 ([LICENSE](LICENSE)
or http://www.apache.org/licenses/LICENSE-2.0).

## Contribution

Unless you explicitly state otherwise, any contribution intentionally submitted
for inclusion in the work by you, as defined in the Apache-2.0 license, shall be
licensed as above, without any additional terms or conditions.
