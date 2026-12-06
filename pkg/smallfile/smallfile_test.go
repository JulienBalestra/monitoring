package smallfile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRead(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		content string
		bufLen  int
		exp     string
		err     bool
	}{
		"counter":     {content: "1234567\n", bufLen: 64, exp: "1234567"},
		"empty":       {content: "", bufLen: 64, exp: ""},
		"newline":     {content: "\n", bufLen: 64, exp: ""},
		"mac":         {content: "aa:bb:cc:dd:ee:ff\n", bufLen: 64, exp: "aa:bb:cc:dd:ee:ff"},
		"exactly fit": {content: "1234\n", bufLen: 5, exp: "1234"},
		"too big":     {content: "12345\n", bufLen: 5, err: true},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(dir, name)
			require.NoError(t, os.WriteFile(p, []byte(tc.content), 0644))
			b, err := Read(p, make([]byte, tc.bufLen))
			if tc.err {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.exp, string(b))
		})
	}
	_, err := Read(filepath.Join(dir, "missing"), make([]byte, 64))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func BenchmarkRead(b *testing.B) {
	p := filepath.Join(b.TempDir(), "rx_bytes")
	require.NoError(b, os.WriteFile(p, []byte("123456789012\n"), 0644))
	var buf [64]byte
	b.ReportAllocs()
	for b.Loop() {
		_, err := Read(p, buf[:])
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkOSReadFile(b *testing.B) {
	p := filepath.Join(b.TempDir(), "rx_bytes")
	require.NoError(b, os.WriteFile(p, []byte("123456789012\n"), 0644))
	b.ReportAllocs()
	for b.Loop() {
		_, err := os.ReadFile(p)
		if err != nil {
			b.Fatal(err)
		}
	}
}
