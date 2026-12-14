// Package archive reads the folder-based Signal backup ("SignalBackups", written by Signal
// Android, iOS and Desktop) that is protected by the 64-character recovery key.
//
// A snapshot folder signal-backup-YYYY-MM-DD-HH-MM-SS holds
//
//	metadata  the backup id, encrypted with a key derived from the recovery key
//	main      IV(16) | AES-256-CBC(gzip(length-delimited protobufs)) | HMAC-SHA256(32)
//	files     list of the media files this snapshot refers to
//
// Media lives next to the snapshots in files/ and is not read here.
//
// Key derivation and layout follow libsignal (rust/account-keys/src/backup.rs,
// rust/message-backup/src/key.rs and frame.rs) and Signal-Desktop
// (ts/services/backups); the test pins the derivation to libsignal's own vectors.
package archive

import (
	"bufio"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/protobuf/encoding/protodelim"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/GENOVATE-GmbH/signal-back/archivepb"
)

// SchemaCommit is the libsignal commit that archivepb/backup.proto was taken from.
const SchemaCommit = "08a4b5ade3ed"

// ErrDecrypt means that the recovery key does not fit the backup or that the backup is damaged.
var ErrDecrypt = errors.New("decryption error: wrong recovery key or corrupt backup")

const (
	keyLength = 64 // characters of the recovery key (account entropy pool)
	ivLength  = aes.BlockSize
	macLength = sha256.Size
	// Largest frame accepted. Frames are single contacts, chats and messages.
	maxFrame = 64 << 20
)

// Signal shows the key in capitals, in groups of four, optionally with O and 0 replaced.
var displayed = strings.NewReplacer(" ", "", "\t", "", "\n", "", "\r", "", "#", "o", "=", "0")

// NormalizeKey turns a recovery key as Signal displays it into the stored form.
func NormalizeKey(key string) (string, error) {
	key = strings.ToLower(displayed.Replace(key))
	if len(key) != keyLength {
		return "", fmt.Errorf("recovery key must have %d characters, got %d", keyLength, len(key))
	}
	for _, c := range key {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return "", errors.New("recovery key may only contain letters and digits")
		}
	}
	return key, nil
}

type keys struct {
	backup   []byte // 32 bytes, root of everything below
	metadata []byte // 32 bytes, encrypts the backup id in the metadata file
}

func deriveKeys(recoveryKey string) (keys, error) {
	recoveryKey, err := NormalizeKey(recoveryKey)
	if err != nil {
		return keys{}, err
	}
	backup, err := hkdf.Key(sha256.New, []byte(recoveryKey), nil, "20240801_SIGNAL_BACKUP_KEY", 32)
	if err != nil {
		return keys{}, err
	}
	metadata, err := hkdf.Key(sha256.New, backup, nil, "20241011_SIGNAL_LOCAL_BACKUP_METADATA_KEY", 32)
	return keys{backup, metadata}, err
}

// messageKeys returns the HMAC key and the AES key of the main file.
func (k keys) messageKeys(backupID []byte) (macKey, aesKey []byte, err error) {
	out, err := hkdf.Key(sha256.New, k.backup, nil, "20241007_SIGNAL_BACKUP_ENCRYPT_MESSAGE_BACKUP:"+string(backupID), 64)
	if err != nil {
		return nil, nil, err
	}
	return out[:32], out[32:], nil
}

// backupIDStream is AES-256-CTR with a 12-byte nonce and a 32-bit counter starting at zero.
func (k keys) backupIDStream(iv []byte) (cipher.Stream, error) {
	if len(iv) != 12 {
		return nil, fmt.Errorf("metadata: nonce has %d bytes, want 12", len(iv))
	}
	block, err := aes.NewCipher(k.metadata)
	if err != nil {
		return nil, err
	}
	return cipher.NewCTR(block, append(append([]byte{}, iv...), 0, 0, 0, 0)), nil
}

// backupID decrypts the backup id from the metadata file:
// Metadata { uint32 version = 1; EncryptedBackupId backupId = 2 { bytes iv = 1; bytes encryptedId = 2; } }
func (k keys) backupID(metadata []byte) ([]byte, error) {
	var iv, id []byte
	err := fields(metadata, func(num protowire.Number, value []byte) error {
		if num != 2 {
			return nil
		}
		return fields(value, func(num protowire.Number, value []byte) error {
			switch num {
			case 1:
				iv = value
			case 2:
				id = value
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if len(id) != 16 {
		return nil, errors.New("metadata: no encrypted backup id")
	}
	stream, err := k.backupIDStream(iv)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(id))
	stream.XORKeyStream(out, id)
	return out, nil
}

// fields calls fn for every length-delimited field of a protobuf message and skips the others.
func fields(msg []byte, fn func(protowire.Number, []byte) error) error {
	for len(msg) > 0 {
		num, typ, n := protowire.ConsumeTag(msg)
		if n < 0 {
			return errors.New("metadata: malformed")
		}
		msg = msg[n:]
		if typ == protowire.BytesType {
			value, n := protowire.ConsumeBytes(msg)
			if n < 0 {
				return errors.New("metadata: malformed")
			}
			if err := fn(num, value); err != nil {
				return err
			}
			msg = msg[n:]
			continue
		}
		n = protowire.ConsumeFieldValue(num, typ, msg)
		if n < 0 {
			return errors.New("metadata: malformed")
		}
		msg = msg[n:]
	}
	return nil
}

// Find returns the snapshot folder for path: path itself if it is one, otherwise the
// newest snapshot inside it (their names sort by date).
func Find(path string) (string, error) {
	if isSnapshot(path) {
		return path, nil
	}
	found, err := filepath.Glob(filepath.Join(path, "signal-backup-*"))
	if err != nil {
		return "", err
	}
	for i := len(found) - 1; i >= 0; i-- {
		if isSnapshot(found[i]) {
			return found[i], nil
		}
	}
	return "", fmt.Errorf("no backup snapshot (a folder with the files main and metadata) in %s", path)
}

func isSnapshot(dir string) bool {
	for _, name := range []string{"main", "metadata"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// Reader reads the frames of one snapshot.
type Reader struct {
	Info *archivepb.BackupInfo

	file   *os.File
	frames *bufio.Reader
}

// Open checks the integrity of the snapshot at path (a snapshot folder or the folder that
// holds snapshots) and decrypts its header. A wrong key yields ErrDecrypt.
func Open(path, recoveryKey string) (*Reader, error) {
	k, err := deriveKeys(recoveryKey)
	if err != nil {
		return nil, err
	}
	dir, err := Find(path)
	if err != nil {
		return nil, err
	}
	metadata, err := os.ReadFile(filepath.Join(dir, "metadata"))
	if err != nil {
		return nil, err
	}
	id, err := k.backupID(metadata)
	if err != nil {
		return nil, err
	}
	macKey, aesKey, err := k.messageKeys(id)
	if err != nil {
		return nil, err
	}

	file, err := os.Open(filepath.Join(dir, "main"))
	if err != nil {
		return nil, err
	}
	r, err := newReader(file, macKey, aesKey)
	if err != nil {
		file.Close()
		return nil, err
	}
	return r, nil
}

func newReader(file *os.File, macKey, aesKey []byte) (*Reader, error) {
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	head := make([]byte, 8)
	if _, err := io.ReadFull(file, head); err == nil && string(head) == "SBACKUP\x01" {
		return nil, errors.New("backup uses forward secrecy (downloaded remote backup), which cannot be decrypted offline")
	}
	size := stat.Size() - ivLength - macLength
	if size <= 0 || size%aes.BlockSize != 0 {
		return nil, fmt.Errorf("main: %w", ErrDecrypt)
	}

	// Authenticate everything before decrypting anything.
	mac := hmac.New(sha256.New, macKey)
	if _, err := io.Copy(mac, io.NewSectionReader(file, 0, ivLength+size)); err != nil {
		return nil, err
	}
	want := make([]byte, macLength)
	if _, err := file.ReadAt(want, ivLength+size); err != nil {
		return nil, err
	}
	if !hmac.Equal(mac.Sum(nil), want) {
		return nil, ErrDecrypt
	}

	iv := make([]byte, ivLength)
	if _, err := file.ReadAt(iv, 0); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, err
	}
	plain := &cbcReader{src: io.NewSectionReader(file, ivLength, size), mode: cipher.NewCBCDecrypter(block, iv)}
	unzip, err := gzip.NewReader(plain)
	if err != nil {
		return nil, fmt.Errorf("main: %w", err)
	}
	unzip.Multistream(false) // zero padding and PKCS#7 follow the gzip stream

	r := &Reader{Info: &archivepb.BackupInfo{}, file: file, frames: bufio.NewReader(unzip)}
	if err := unmarshal.UnmarshalFrom(r.frames, r.Info); err != nil {
		return nil, fmt.Errorf("main: backup info: %w", err)
	}
	return r, nil
}

var unmarshal = protodelim.UnmarshalOptions{MaxSize: maxFrame}

// Frame returns the next frame, io.EOF after the last one.
func (r *Reader) Frame() (*archivepb.Frame, error) {
	frame := &archivepb.Frame{}
	if err := unmarshal.UnmarshalFrom(r.frames, frame); err != nil {
		if err == io.EOF {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("main: frame: %w", err)
	}
	return frame, nil
}

// Close closes the snapshot.
func (r *Reader) Close() error {
	return r.file.Close()
}

// cbcReader decrypts src block by block.
type cbcReader struct {
	src  io.Reader
	mode cipher.BlockMode
	buf  [4096]byte
	rest []byte
}

func (c *cbcReader) Read(p []byte) (int, error) {
	if len(c.rest) == 0 {
		// The source length is a multiple of the block size (checked in newReader).
		n, err := io.ReadFull(c.src, c.buf[:])
		if n == 0 {
			return 0, err
		}
		n -= n % aes.BlockSize
		c.mode.CryptBlocks(c.buf[:n], c.buf[:n])
		c.rest = c.buf[:n]
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}
