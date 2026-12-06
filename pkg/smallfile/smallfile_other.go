//go:build !unix

package smallfile

import (
	"io"
	"os"
)

// read reads path into buf, truncated reports that the file is bigger than buf.
func read(path string, buf []byte) (n int, truncated bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	n, err = io.ReadFull(f, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return n, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	m, _ := f.Read(make([]byte, 1))
	return n, m > 0, nil
}
