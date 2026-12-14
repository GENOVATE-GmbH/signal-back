// Modified 2026 for the fork github.com/GENOVATE-GmbH/signal-back, see CHANGELOG.md and NOTICE.

package types

import (
	"io"
)

// MultiWriter is a convenience wrapper around an io.Writer to allow multiple
// consecutive (safe) writes.
type MultiWriter struct {
	io.Writer
	err error
}

// NewMultiWriter returns a new instance of a multi writer.
func NewMultiWriter(w io.Writer) *MultiWriter {
	return &MultiWriter{w, nil}
}

// W writes a slice of bytes to the underlying writer, or silently fails if
// there was a previous error.
func (w *MultiWriter) W(p []byte) {
	if w.err != nil {
		return
	}
	_, w.err = w.Write(p)
}

// Error returns the final error message of the writer.
func (w *MultiWriter) Error() error {
	return w.err
}

// Remove delimiters such as () or "" that may wrap a substring
func Unwrap(s string, delim string) string {
	if len(s) > 2 && s[0] == delim[0] && s[len(s)-1] == delim[1] {
		return s[1 : len(s)-1]
	} else {
		return s
	}
}
