package types

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/GENOVATE-GmbH/signal-back/signal"
	"google.golang.org/protobuf/proto"
)

const password = "12345 67890 12345 67890 12345 67890"

// Key derivation must match Signal Android. These values were produced by the
// unmodified upstream code (sean-gugler/signal-back v0.2.1) for this password and salt.
func TestDeriveKeysMatchesUpstream(t *testing.T) {
	salt := bytes.Repeat([]byte{0x5a}, 32)
	cipherKey, macKey, err := deriveKeys(password, salt)
	if err != nil {
		t.Fatal(err)
	}
	got := append(cipherKey, macKey...)
	want, err := os.ReadFile(filepath.Join("testdata", "keys-upstream.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("keys differ from upstream:\n got %x\nwant %x", got, want)
	}
}

func writeBackup(t *testing.T, attachment []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "signal-test.backup")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	w, err := NewWriter(file, password)
	if err != nil {
		t.Fatal(err)
	}
	steps := []error{
		w.WriteFrame(&signal.BackupFrame{Version: &signal.DatabaseVersion{Version: proto.Uint32(215)}}),
		w.WriteFrame(&signal.BackupFrame{Statement: &signal.SqlStatement{
			Statement:  proto.String("INSERT INTO message VALUES (?,?)"),
			Parameters: []*signal.SqlStatement_SqlParameter{{IntegerParameter: proto.Uint64(7)}, {StringParameter: proto.String("hallo")}},
		}}),
		w.WriteFrame(&signal.BackupFrame{Attachment: &signal.Attachment{RowId: proto.Uint64(1), Length: proto.Uint32(uint32(len(attachment)))}}),
		w.WriteAttachment(attachment),
		w.WriteFrame(&signal.BackupFrame{Statement: &signal.SqlStatement{Statement: proto.String("after attachment")}}),
		w.Close(),
	}
	if err := errors.Join(steps...); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRoundTrip(t *testing.T) {
	attachment := bytes.Repeat([]byte("signal"), 3000) // larger than ATTACHMENT_BUFFER_SIZE
	path := writeBackup(t, attachment)

	for _, extract := range []bool{true, false} {
		bf, err := NewBackupFile(path, password)
		if err != nil {
			t.Fatal(err)
		}
		var statements []string
		var got bytes.Buffer
		frames, sawEnd := 0, false
		fns := ConsumeFuncs{
			FrameFunc: func(f *signal.BackupFrame, _ int64, _ uint32) error {
				frames++
				sawEnd = f.GetEnd()
				return nil
			},
			StatementFunc: func(s *signal.SqlStatement) error {
				statements = append(statements, s.GetStatement())
				return nil
			},
		}
		if extract {
			fns.AttachmentFunc = func(a *signal.Attachment) error { return bf.DecryptAttachment(a.GetLength(), &got) }
		}
		if err := bf.Consume(fns); err != nil {
			t.Fatal(err)
		}
		if frames != 5 || !sawEnd || len(statements) != 2 || statements[1] != "after attachment" {
			t.Errorf("extract=%v: frames=%d end=%v statements=%q", extract, frames, sawEnd, statements)
		}
		if extract && !bytes.Equal(got.Bytes(), attachment) {
			t.Errorf("attachment differs: %d bytes", got.Len())
		}
	}
}

func TestWrongPassword(t *testing.T) {
	bf, err := NewBackupFile(writeBackup(t, nil), "00000 00000 00000 00000 00000 00000")
	if err != nil {
		t.Fatal(err)
	}
	if err := bf.Consume(ConsumeFuncs{}); !errors.Is(err, ErrDecrypt) {
		t.Errorf("got %v, want ErrDecrypt", err)
	}
}

// Damaged files must end in an error, not in a panic or a huge allocation.
func TestCorruptFile(t *testing.T) {
	good, err := os.ReadFile(writeBackup(t, []byte("attachment")))
	if err != nil {
		t.Fatal(err)
	}
	damaged := bytes.Clone(good)
	damaged[len(damaged)-30] ^= 0xff
	for name, data := range map[string][]byte{
		"empty":            {},
		"not a backup":     []byte("PK\x03\x04 this is something else entirely"),
		"truncated header": good[:20],
		"truncated frame":  good[:len(good)-5],
		"flipped byte":     damaged,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "broken.backup")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			bf, err := NewBackupFile(path, password)
			if err == nil {
				err = bf.Consume(ConsumeFuncs{AttachmentFunc: func(a *signal.Attachment) error {
					return bf.DecryptAttachment(a.GetLength(), &bytes.Buffer{})
				}})
			}
			if err == nil {
				t.Error("no error for damaged file")
			}
		})
	}
}
