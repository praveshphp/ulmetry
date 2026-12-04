package host

import (
	"io"
	"os"
)

// readSmall reads at most 4 KiB of a file. Used for one-off reads such as
// /etc/machine-id, where a reusable buffer is not worth it.
func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 4096))
}
