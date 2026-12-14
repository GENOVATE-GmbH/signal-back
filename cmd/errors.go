package cmd

import "fmt"

// wrap adds context to an error; nil stays nil.
func wrap(err error, msg string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", msg, err)
}
