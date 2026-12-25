//go:build !linux

package main

import (
	"errors"
	"os"
)

// CrossBits runs in a Linux container. Elsewhere, credentials are only read from a pipe or a file.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func readHidden(*os.File) (string, error) {
	return "", errors.New("send the credential from a file: crossbits … < file")
}
