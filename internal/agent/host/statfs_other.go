//go:build !linux

package host

import "errors"

// fsUsage is only implemented on Linux. This stub lets the package (and its
// tests) compile on Windows and macOS for development.
func fsUsage(string) (usage, error) {
	return usage{}, errors.New("statfs: not supported on this OS")
}
