package macvendor

import (
	"strings"

	"github.com/JulienBalestra/monitoring/pkg/macvendor/generated"
)

const (
	UnknownVendor = "unknown"

	// prefixLen is the length of a MAC address prefix: "aa-bb-cc"
	prefixLen = 8
)

// GetVendorWithPrefix returns the vendor of a MAC address prefix like "aa-bb-cc" or "AA:BB:CC".
// The lookup doesn't allocate.
func GetVendorWithPrefix(p string) (string, bool) {
	if len(p) != prefixLen {
		return "", false
	}
	prefix, ok := parsePrefix(p)
	if !ok {
		return "", false
	}
	return lookup(prefix)
}

func GetVendorWithMac(s string) (string, bool) {
	if len(s) < prefixLen {
		return "", false
	}
	return GetVendorWithPrefix(s[:prefixLen])
}

func GetVendorWithMacOrUnknown(s string) string {
	m, ok := GetVendorWithMac(s)
	if !ok {
		return UnknownVendor
	}
	return m
}

func GetVendor(s string) (string, bool) {
	if len(s) < prefixLen {
		return "", false
	}
	if len(s) == prefixLen {
		return GetVendorWithPrefix(s)
	}
	return GetVendorWithMac(s)
}

func NormaliseMacAddress(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, ":", "-")
	return s
}

func NormaliseMacAddressBytes(b []byte) string {
	return NormaliseMacAddress(string(b))
}

// parsePrefix decodes the 24 bits of "aa-bb-cc", with '-' or ':' separators, in any case.
func parsePrefix(p string) (uint32, bool) {
	var prefix uint32
	for i := 0; i < prefixLen; i++ {
		c := p[i]
		if i == 2 || i == 5 {
			if c != '-' && c != ':' {
				return 0, false
			}
			continue
		}
		var nibble byte
		switch {
		case '0' <= c && c <= '9':
			nibble = c - '0'
		case 'a' <= c && c <= 'f':
			nibble = c - 'a' + 10
		case 'A' <= c && c <= 'F':
			nibble = c - 'A' + 10
		default:
			return 0, false
		}
		prefix = prefix<<4 | uint32(nibble)
	}
	return prefix, true
}

func lookup(prefix uint32) (string, bool) {
	ouis := generated.OUIs[:]
	// binary search of the first OUI >= prefix
	lo, hi := 0, len(ouis)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if ouis[m].Prefix < prefix {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo == len(ouis) || ouis[lo].Prefix != prefix {
		return "", false
	}
	v := generated.Vendors[ouis[lo].Offset:]
	return v[:strings.IndexByte(v, '\n')], true
}
