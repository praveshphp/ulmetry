//go:build !linux

package proc

// ownerUID is Linux-only; elsewhere it reports root so tests still compile.
func ownerUID(string) uint32 { return 0 }
