//go:build !linux && !windows

package keycustody

import "errors"

func replaceFile(string, string) error {
	return errors.New("safe owner-envelope replacement is unsupported on this platform")
}
