package types

import (
	"errors"
	"fmt"
)

// ErrDecrypt is returned when a frame or attachment fails its integrity
// check: the password is wrong or the file is corrupt.
var ErrDecrypt = errors.New("decryption error: wrong password or corrupt file")

// wrap adds context to an error; nil stays nil.
func wrap(err error, msg string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", msg, err)
}
