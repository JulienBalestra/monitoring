//go:build unix

package smallfile

import (
	"os"
	"syscall"
)

// read reads path into buf with the syscalls: os.Open registers procfs and sysfs files to the netpoller,
// which costs two more syscalls. truncated reports that the file is bigger than buf.
func read(path string, buf []byte) (n int, truncated bool, err error) {
	var fd int
	for {
		fd, err = syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return 0, false, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer syscall.Close(fd)

	var probe [1]byte
	for {
		b := buf[n:]
		if len(b) == 0 {
			// buf is full: is there more?
			b = probe[:]
		}
		m, err := syscall.Read(fd, b)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, false, &os.PathError{Op: "read", Path: path, Err: err}
		}
		if m == 0 {
			return n, false, nil
		}
		if len(buf[n:]) == 0 {
			return n, true, nil
		}
		n += m
	}
}
