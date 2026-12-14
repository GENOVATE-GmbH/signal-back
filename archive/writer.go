package archive

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"os"
	"path/filepath"

	"google.golang.org/protobuf/encoding/protodelim"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/GENOVATE-GmbH/signal-back/archivepb"
)

// Write creates a snapshot folder dir with the given content, encrypted for recoveryKey.
// It exists to produce test data; the whole backup is held in memory.
func Write(dir, recoveryKey string, info *archivepb.BackupInfo, frames []*archivepb.Frame) error {
	k, err := deriveKeys(recoveryKey)
	if err != nil {
		return err
	}
	random := make([]byte, 16+12+ivLength) // backup id, metadata nonce, IV
	if _, err := rand.Read(random); err != nil {
		return err
	}
	id, nonce, iv := random[:16], random[16:28], random[28:]

	stream, err := k.backupIDStream(nonce)
	if err != nil {
		return err
	}
	encryptedID := make([]byte, len(id))
	stream.XORKeyStream(encryptedID, id)
	sub := protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), nonce)
	sub = protowire.AppendBytes(protowire.AppendTag(sub, 2, protowire.BytesType), encryptedID)
	metadata := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1)
	metadata = protowire.AppendBytes(protowire.AppendTag(metadata, 2, protowire.BytesType), sub)

	var plain bytes.Buffer
	zip := gzip.NewWriter(&plain)
	if _, err := protodelim.MarshalTo(zip, info); err != nil {
		return err
	}
	for _, frame := range frames {
		if _, err := protodelim.MarshalTo(zip, frame); err != nil {
			return err
		}
	}
	if err := zip.Close(); err != nil {
		return err
	}
	pad := aes.BlockSize - plain.Len()%aes.BlockSize
	plain.Write(bytes.Repeat([]byte{byte(pad)}, pad))

	macKey, aesKey, err := k.messageKeys(id)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return err
	}
	main := append(append([]byte{}, iv...), plain.Bytes()...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(main[ivLength:], main[ivLength:])
	mac := hmac.New(sha256.New, macKey)
	mac.Write(main)
	main = mac.Sum(main)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, content := range map[string][]byte{"metadata": metadata, "main": main, "files": nil} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			return err
		}
	}
	return nil
}
