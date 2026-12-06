// Package smallfile reads the small files of procfs and sysfs, like /sys/class/net/eth0/statistics/rx_bytes.
package smallfile

import (
	"bytes"
	"fmt"
)

// Read reads the file at path into buf, and returns its content without the surrounding white spaces.
// Unlike os.ReadFile, it doesn't stat the file nor allocate: sysfs reports a 4096 bytes size for each file,
// so os.ReadFile allocates more than 4KB for each read of a counter.
// It returns an error when the content doesn't fit in buf.
func Read(path string, buf []byte) ([]byte, error) {
	n, truncated, err := read(path, buf)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("%s is bigger than %d bytes", path, len(buf))
	}
	return bytes.TrimSpace(buf[:n]), nil
}
