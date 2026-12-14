package archive

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/GENOVATE-GmbH/signal-back/archivepb"
)

// Vectors of libsignal: account-keys/src/backup.rs and message-backup/src/key.rs (legacy key).
const testKey = "dtjs858asj6tv0jzsqrsmj0ubp335pisj98e9ssnss8myoc08drhtcktyawvx45l"

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDeriveKeysMatchesLibsignal(t *testing.T) {
	// As Signal displays it: capitals, groups of four, O and 0 replaced.
	shown := strings.NewReplacer("O", "#", "0", "=").Replace(strings.ToUpper(testKey))
	var grouped []string
	for i := 0; i < len(shown); i += 4 {
		grouped = append(grouped, shown[i:i+4])
	}
	for _, key := range []string{testKey, strings.Join(grouped, " ") + "\n"} {
		k, err := deriveKeys(key)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(k.backup, unhex(t, "ea26a2ddb5dba5ef9e34e1b8dea1f5ae7f255306a6d2d883e542306eaa9fe985")) {
			t.Errorf("backup key wrong for %q", key)
		}
		macKey, aesKey, err := k.messageKeys(unhex(t, "8a624fbc45379043f39f1391cddc5fe8"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(macKey, unhex(t, "f425e22a607c529717e1e1b29f9fe139f9d1c7e7d01e371c7753c544a3026649")) ||
			!bytes.Equal(aesKey, unhex(t, "e143f4ad5668d8bfed2f88562f0693f53bda2c0e55c9d71730f30e24695fd6df")) {
			t.Errorf("message keys wrong for %q", key)
		}
	}
	for _, bad := range []string{"", testKey[1:], testKey[1:] + "!"} {
		if _, err := deriveKeys(bad); err == nil {
			t.Errorf("key %q accepted", bad)
		}
	}
}

func frames(n int) []*archivepb.Frame {
	out := make([]*archivepb.Frame, n)
	for i := range out {
		out[i] = &archivepb.Frame{Item: &archivepb.Frame_Recipient{Recipient: &archivepb.Recipient{Id: uint64(i + 1)}}}
	}
	return out
}

func TestRoundTrip(t *testing.T) {
	base := t.TempDir()
	older, newer := filepath.Join(base, "signal-backup-2026-12-01-08-00-00"), filepath.Join(base, "signal-backup-2026-12-02-08-00-00")
	if err := Write(older, testKey, &archivepb.BackupInfo{Version: 1}, nil); err != nil {
		t.Fatal(err)
	}
	// Enough frames to span several decryption buffers.
	want := frames(5000)
	if err := Write(newer, testKey, &archivepb.BackupInfo{Version: 1, BackupTimeMs: 42}, want); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{base, newer} { // the base folder resolves to the newest snapshot
		r, err := Open(path, strings.ToUpper(testKey))
		if err != nil {
			t.Fatal(err)
		}
		if r.Info.GetBackupTimeMs() != 42 {
			t.Errorf("%s: backup info wrong: %v", path, r.Info)
		}
		for i := 0; ; i++ {
			frame, err := r.Frame()
			if err == io.EOF {
				if i != len(want) {
					t.Errorf("%s: got %d frames, want %d", path, i, len(want))
				}
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(frame, want[i]) {
				t.Fatalf("%s: frame %d wrong: %v", path, i, frame)
			}
		}
		r.Close()
	}
}

func TestRejectsWrongKeyAndDamage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "signal-backup-2026-12-01-08-00-00")
	if err := Write(dir, testKey, &archivepb.BackupInfo{Version: 1}, frames(3)); err != nil {
		t.Fatal(err)
	}
	other := "a" + testKey[1:]
	if _, err := Open(dir, other); !errors.Is(err, ErrDecrypt) {
		t.Errorf("wrong key: %v", err)
	}

	main := filepath.Join(dir, "main")
	good, err := os.ReadFile(main)
	if err != nil {
		t.Fatal(err)
	}
	damaged := map[string][]byte{
		"flipped bit": append(append([]byte{}, good[:40]...), append([]byte{good[40] ^ 1}, good[41:]...)...),
		"truncated":   good[:len(good)-16],
		"too short":   good[:20],
		"empty":       nil,
		"remote":      append([]byte("SBACKUP\x01"), good...),
	}
	for name, content := range damaged {
		if err := os.WriteFile(main, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if r, err := Open(dir, testKey); err == nil {
			r.Close()
			t.Errorf("%s: opened", name)
		}
	}

	if _, err := Open(t.TempDir(), testKey); err == nil {
		t.Error("folder without snapshot opened")
	}
}
