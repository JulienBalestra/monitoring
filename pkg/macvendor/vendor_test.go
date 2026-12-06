package macvendor

import (
	"strings"
	"testing"

	"github.com/JulienBalestra/monitoring/pkg/macvendor/generated"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetVendor(t *testing.T) {
	for _, tc := range []struct {
		s  string
		ok bool
		e  string
	}{
		{
			"b8-27-eb-8a-ee-5c",
			true,
			"raspberry-pi-foundation",
		},
		{
			"b8-27-eb",
			true,
			"raspberry-pi-foundation",
		},
		{
			"B8-27-eb",
			true,
			"raspberry-pi-foundation",
		},
		{
			"B8-27-EB",
			true,
			"raspberry-pi-foundation",
		},
		{
			"no-mac-EB",
			false,
			"",
		},
		{
			"",
			false,
			"",
		},
	} {
		t.Run("", func(t *testing.T) {
			s, ok := GetVendor(tc.s)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.e, s)
		})
	}
}

func TestGetVendorWithMacOrUnknown(t *testing.T) {
	for _, tc := range []struct {
		s string
		e string
	}{
		{"b8-27-eb-8a-ee-5c", "raspberry-pi-foundation"},
		{"B8:27:EB:8A:EE:5C", "raspberry-pi-foundation"},
		{"b8-27-eb", "raspberry-pi-foundation"},
		// short values, like the IAID of a DHCPv6 lease, or a missing field
		{"", UnknownVendor},
		{"1234567", UnknownVendor},
		{"b8-27-e", UnknownVendor},
		{"b8.27.eb.8a.ee.5c", UnknownVendor},
		{"zz-27-eb-8a-ee-5c", UnknownVendor},
		// not registered
		{"02-00-00-00-00-00", UnknownVendor},
		// registered with an empty vendor name
		{"04-20-8a-00-00-00", UnknownVendor},
	} {
		t.Run(tc.s, func(t *testing.T) {
			assert.Equal(t, tc.e, GetVendorWithMacOrUnknown(tc.s))
		})
	}
}

func TestGetVendorWithPrefixFullMac(t *testing.T) {
	_, ok := GetVendorWithPrefix("b8-27-eb-8a-ee-5c")
	assert.False(t, ok, "a prefix is exactly 8 characters long")
}

func TestGeneratedTables(t *testing.T) {
	ouis := generated.OUIs[:]
	require.NotEmpty(t, ouis)
	for i, o := range ouis {
		require.LessOrEqual(t, o.Prefix, uint32(0xffffff), "%06x", o.Prefix)
		if i > 0 {
			require.Less(t, ouis[i-1].Prefix, o.Prefix, "OUIs must be strictly sorted")
		}
		require.Less(t, int(o.Offset), len(generated.Vendors), "%06x", o.Prefix)
		if o.Offset > 0 {
			require.Equal(t, byte('\n'), generated.Vendors[o.Offset-1], "%06x must point at the start of a name", o.Prefix)
		}
		v := generated.Vendors[o.Offset:]
		require.Greater(t, strings.IndexByte(v, '\n'), 0, "%06x must point at a non-empty name", o.Prefix)
	}
	require.True(t, strings.HasSuffix(generated.Vendors, "\n"))
}
