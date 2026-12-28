//go:build linux

package keycustody

import "os"

func replaceFile(source, destination string) error {
	return os.Rename(source, destination)
}
