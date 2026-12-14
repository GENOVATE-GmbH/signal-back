// Modified 2026 for the fork github.com/GENOVATE-GmbH/signal-back, see CHANGELOG.md and NOTICE.

package types

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strings"

	"github.com/GENOVATE-GmbH/signal-back/signal"
	"google.golang.org/protobuf/proto"
)

// ATTACHMENT_BUFFER_SIZE is the size of the buffer in bytes used for decrypting attachments.
// Larger values of this consume more memory, but have been measured to not actually decrease
// the overall time taken.
const ATTACHMENT_BUFFER_SIZE = 8192

// macSize is the length of the truncated HMAC-SHA256 after every frame and attachment.
const macSize = 10

// maxVersion is the newest backup file format this package understands.
const maxVersion = 1

// ProtoCommitHash is the commit hash of the Signal Protobuf spec.
var ProtoCommitHash = "c6473ca"

var ProtoCommitURL = fmt.Sprintf("https://github.com/signalapp/Signal-Android/blob/%s/app/src/main/protowire/Backups.proto", ProtoCommitHash)

// BackupFile stores information about a given backup file.
//
// Decrypting a backup is done by consuming the underlying file buffer. Attemtping to read from a
// BackupFile after it is consumed will return an error.
//
// Closing the underlying file handle is the responsibilty of the programmer if implementing the
// iteration manually, or is done as part of the Consume method.
type BackupFile struct {
	file      *os.File
	Version   uint32
	FileSize  int64
	CipherKey []byte
	MacKey    []byte
	Mac       hash.Hash
	IV        []byte
	Salt      []byte
	Counter   uint32
}

// NewBackupFile initialises a backup file for reading using the provided path
// and password.
func NewBackupFile(path, password string) (bf *BackupFile, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, wrap(err, "unable to open backup file")
	}
	defer func() {
		if err != nil {
			file.Close()
		}
	}()

	info, err := file.Stat()
	if err != nil {
		return nil, wrap(err, "unable to get size of backup file")
	}
	size := info.Size()

	headerLengthBytes := make([]byte, 4)
	if _, err = io.ReadFull(file, headerLengthBytes); err != nil {
		return nil, wrap(err, "failed to read headerLengthBytes")
	}
	headerLength := binary.BigEndian.Uint32(headerLengthBytes)
	if int64(headerLength) > size {
		return nil, errors.New("header is longer than the file: not a Signal backup")
	}

	headerFrame := make([]byte, headerLength)
	if _, err = io.ReadFull(file, headerFrame); err != nil {
		return nil, wrap(err, "failed to read headerFrame")
	}
	frame := &signal.BackupFrame{}
	if err = proto.Unmarshal(headerFrame, frame); err != nil {
		return nil, wrap(err, "failed to decode header")
	}

	version := frame.GetHeader().GetVersion()
	if version > maxVersion {
		return nil, fmt.Errorf("File Version %d not yet supported", version)
	}

	iv := frame.GetHeader().GetIv()
	if len(iv) != aes.BlockSize {
		return nil, errors.New("No IV in header")
	}
	salt := frame.GetHeader().GetSalt()

	cipherKey, macKey, err := deriveKeys(password, salt)
	if err != nil {
		return nil, err
	}

	return &BackupFile{
		file:      file,
		Version:   version,
		FileSize:  size,
		CipherKey: cipherKey,
		MacKey:    macKey,
		Mac:       hmac.New(sha256.New, macKey),
		IV:        iv,
		Salt:      salt,
		Counter:   binary.BigEndian.Uint32(iv),
	}, nil
}

// stream returns the key stream for the next frame or attachment and advances the counter.
func (bf *BackupFile) stream() (cipher.Stream, error) {
	binary.BigEndian.PutUint32(bf.IV, bf.Counter)
	bf.Counter++

	aesCipher, err := aes.NewCipher(bf.CipherKey)
	if err != nil {
		return nil, wrap(err, "Bad cipher")
	}
	return cipher.NewCTR(aesCipher, bf.IV), nil
}

// Frame returns the next frame in the file and its length on disk
// (payload and MAC, without the 4 length bytes). At the end of the file the
// error is io.EOF.
func (bf *BackupFile) Frame() (uint32, *signal.BackupFrame, error) {
	length := make([]byte, 4)
	if _, err := io.ReadFull(bf.file, length); err != nil {
		if err == io.ErrUnexpectedEOF {
			return 0, nil, wrap(err, "truncated frame length")
		}
		return 0, nil, err
	}

	stream, err := bf.stream()
	if err != nil {
		return 0, nil, err
	}

	bf.Mac.Reset()

	if bf.Version >= 1 {
		// Frame length is also encrypted
		bf.Mac.Write(length)
		stream.XORKeyStream(length, length)
	}

	// The length is not authenticated yet: check it before allocating.
	frameLength := binary.BigEndian.Uint32(length)
	if frameLength < macSize || int64(frameLength) > bf.FileSize {
		return 0, nil, ErrDecrypt
	}
	frame := make([]byte, frameLength)
	if _, err := io.ReadFull(bf.file, frame); err != nil {
		return 0, nil, wrap(err, "truncated frame")
	}

	messageLength := len(frame) - macSize
	theirMac := frame[messageLength:]

	bf.Mac.Write(frame[:messageLength])
	ourMac := bf.Mac.Sum(nil)[:macSize]

	if !hmac.Equal(theirMac, ourMac) {
		return 0, nil, ErrDecrypt
	}

	output := make([]byte, messageLength)
	stream.XORKeyStream(output, frame[:messageLength])

	decoded := new(signal.BackupFrame)
	if err := proto.Unmarshal(output, decoded); err != nil {
		return 0, nil, wrap(err, "failed to decode frame")
	}

	return frameLength, decoded, nil
}

// DecryptAttachment reads the attachment immediately next in the file's bytes, using a streaming
// intermediate buffer of size ATTACHMENT_BUFFER_SIZE. With a nil writer the attachment is skipped
// without being verified.
func (bf *BackupFile) DecryptAttachment(length uint32, out io.Writer) error {
	stream, err := bf.stream()
	if err != nil {
		return err
	}

	if out == nil {
		if _, err := bf.file.Seek(int64(length)+macSize, io.SeekCurrent); err != nil {
			return wrap(err, "failed to seek over attachment data")
		}
		return nil
	}

	bf.Mac.Reset()
	bf.Mac.Write(bf.IV)

	buf := make([]byte, ATTACHMENT_BUFFER_SIZE)
	for remaining := int(length); remaining > 0; {
		chunk := buf[:min(remaining, len(buf))]
		if _, err := io.ReadFull(bf.file, chunk); err != nil {
			return wrap(err, "failed to read attachment data")
		}
		bf.Mac.Write(chunk)

		stream.XORKeyStream(chunk, chunk)
		if _, err := out.Write(chunk); err != nil {
			return wrap(err, "can't write to output")
		}
		remaining -= len(chunk)
	}

	theirMac := make([]byte, macSize)
	if _, err := io.ReadFull(bf.file, theirMac); err != nil {
		return wrap(err, "failed to read attachment MAC")
	}
	ourMac := bf.Mac.Sum(nil)[:macSize]

	if !hmac.Equal(theirMac, ourMac) {
		return ErrDecrypt
	}

	return nil
}

// ConsumeFuncs stores parameters for a Consume operation.
type ConsumeFuncs struct {
	FrameFunc      func(*signal.BackupFrame, int64, uint32) error
	AttachmentFunc func(*signal.Attachment) error
	AvatarFunc     func(*signal.Avatar) error
	StickerFunc    func(*signal.Sticker) error
	PreferenceFunc func(*signal.SharedPreference) error
	KeyValueFunc   func(*signal.KeyValue) error
	StatementFunc  func(*signal.SqlStatement) error
}

// Consume iterates over the backup file using the fields in the provided ConsumeFuncs. When a
// BackupFrame is encountered, the matching function will run.
//
// If any image-related functions are nil (e.g., AttachmentFunc) the default will be to discard the
// next *n* bytes, where n is the Attachment.Length.
//
// The underlying file is closed at the end of the method, and the backup file should be considered
// spent.
func (bf *BackupFile) Consume(fns ConsumeFuncs) error {
	defer bf.Close()

	// frame attachments MUST be handled, even if discarded
	if fns.AttachmentFunc == nil {
		fns.AttachmentFunc = func(a *signal.Attachment) error {
			return bf.DecryptAttachment(a.GetLength(), nil)
		}
	}
	if fns.AvatarFunc == nil {
		fns.AvatarFunc = func(a *signal.Avatar) error {
			return bf.DecryptAttachment(a.GetLength(), nil)
		}
	}
	if fns.StickerFunc == nil {
		fns.StickerFunc = func(a *signal.Sticker) error {
			return bf.DecryptAttachment(a.GetLength(), nil)
		}
	}

	for {
		pos, err := bf.file.Seek(0, io.SeekCurrent)
		if err != nil {
			return wrap(err, "consume [seek]")
		}

		length, f, err := bf.Frame()
		if err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}

		if fn := fns.FrameFunc; fn != nil {
			if err = fn(f, pos, length); err != nil {
				return wrap(err, "consume [frame]")
			}
		}
		if data := f.GetAttachment(); data != nil {
			if err = fns.AttachmentFunc(data); err != nil {
				return wrap(err, "consume [attachment]")
			}
		}
		if data := f.GetAvatar(); data != nil {
			if err = fns.AvatarFunc(data); err != nil {
				return wrap(err, "consume [avatar]")
			}
		}
		if data := f.GetSticker(); data != nil {
			if err = fns.StickerFunc(data); err != nil {
				return wrap(err, "consume [sticker]")
			}
		}
		if fn := fns.PreferenceFunc; fn != nil {
			if data := f.GetPreference(); data != nil {
				if err = fn(data); err != nil {
					return wrap(err, "consume [preference]")
				}
			}
		}
		if fn := fns.KeyValueFunc; fn != nil {
			if data := f.GetKeyValue(); data != nil {
				if err = fn(data); err != nil {
					return wrap(err, "consume [keyvalue]")
				}
			}
		}
		if fn := fns.StatementFunc; fn != nil {
			if data := f.GetStatement(); data != nil {
				if err = fn(data); err != nil {
					return wrap(err, "consume [statement]")
				}
			}
		}
	}
}

func (bf *BackupFile) Close() error {
	return bf.file.Close()
}

// deriveKeys turns the password and the salt of the header into the cipher
// key and the MAC key, as Signal Android does (FullBackupBase.getBackupKey).
func deriveKeys(password string, salt []byte) (cipherKey, macKey []byte, err error) {
	okm, err := hkdf.Key(sha256.New, backupKey(password, salt), make([]byte, sha256.Size), "Backup Export", 64)
	if err != nil {
		return nil, nil, wrap(err, "failed to derive keys")
	}
	return okm[:32], okm[32:], nil
}

func backupKey(password string, salt []byte) []byte {
	digest := sha512.New()
	input := []byte(strings.ReplaceAll(strings.TrimSpace(password), " ", ""))
	hash := input

	if salt != nil {
		digest.Write(salt)
	}

	for range 250000 {
		digest.Write(hash)
		digest.Write(input)
		hash = digest.Sum(nil)
		digest.Reset()
	}

	return hash[:32]
}
