package macvendor

import "testing"

func BenchmarkGetVendorWithMacOrUnknown(b *testing.B) {
	macs := []string{"b8-27-eb-8a-ee-5c", "fc-ff-aa-00-00-00", "00-00-0c-12-34-56", "02-00-00-00-00-00"}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		_ = GetVendorWithMacOrUnknown(macs[i%len(macs)])
	}
}

func BenchmarkGetVendorColon(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_, _ = GetVendor("B8:27:EB:8A:EE:5C")
	}
}
