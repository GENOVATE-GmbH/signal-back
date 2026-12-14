package types

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"io"

	"github.com/GENOVATE-GmbH/signal-back/signal"
	"google.golang.org/protobuf/proto"
)

// Writer creates encrypted backup files (format version 1), the counterpart of
// BackupFile. It is meant for tests and mock data: Signal itself only restores
// backups made by the app.
type Writer struct {
	w       io.Writer
	block   cipher.Block
	mac     hash.Hash
	iv      []byte
	counter uint32
}

// NewWriter writes the header frame with a fresh IV and salt and derives the keys from the password.
func NewWriter(w io.Writer, password string) (*Writer, error) {
	iv, salt := make([]byte, aes.BlockSize), make([]byte, 32)
	rand.Read(iv) // never fails
	rand.Read(salt)

	cipherKey, macKey, err := deriveKeys(password, salt)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cipherKey)
	if err != nil {
		return nil, wrap(err, "Bad cipher")
	}

	header, err := proto.Marshal(&signal.BackupFrame{Header: &signal.Header{Iv: iv, Salt: salt, Version: proto.Uint32(maxVersion)}})
	if err != nil {
		return nil, wrap(err, "failed to encode header")
	}
	if _, err := w.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(header))), header...)); err != nil {
		return nil, wrap(err, "failed to write header")
	}
	return &Writer{w: w, block: block, mac: hmac.New(sha256.New, macKey), iv: iv, counter: binary.BigEndian.Uint32(iv)}, nil
}

func (w *Writer) stream() cipher.Stream {
	binary.BigEndian.PutUint32(w.iv, w.counter)
	w.counter++
	return cipher.NewCTR(w.block, w.iv)
}

// WriteFrame encrypts one frame. A frame with an Attachment, Avatar or Sticker
// must be followed by WriteAttachment with exactly Length bytes.
func (w *Writer) WriteFrame(f *signal.BackupFrame) error {
	plain, err := proto.Marshal(f)
	if err != nil {
		return wrap(err, "failed to encode frame")
	}
	// Length (payload + MAC) and payload share one key stream.
	frame := append(binary.BigEndian.AppendUint32(nil, uint32(len(plain)+macSize)), plain...)
	w.stream().XORKeyStream(frame, frame)
	w.mac.Reset()
	w.mac.Write(frame)
	_, err = w.w.Write(w.mac.Sum(frame)[:len(frame)+macSize])
	return wrap(err, "failed to write frame")
}

// WriteAttachment encrypts the raw bytes that follow an Attachment, Avatar or Sticker frame.
func (w *Writer) WriteAttachment(data []byte) error {
	stream := w.stream()
	out := make([]byte, len(data))
	stream.XORKeyStream(out, data)
	w.mac.Reset()
	w.mac.Write(w.iv)
	w.mac.Write(out)
	_, err := w.w.Write(w.mac.Sum(out)[:len(out)+macSize])
	return wrap(err, "failed to write attachment")
}

// Close writes the end frame. It does not close the underlying writer.
func (w *Writer) Close() error {
	return w.WriteFrame(&signal.BackupFrame{End: proto.Bool(true)})
}
