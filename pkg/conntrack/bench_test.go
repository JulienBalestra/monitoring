package conntrack

import "testing"

func BenchmarkGetConntrackRecords(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_, _, err := GetConntrackRecords("fixtures/conntrack.txt")
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkForEachRecord(b *testing.B) {
	counts := make(map[string]int)
	b.ReportAllocs()
	for b.Loop() {
		clear(counts)
		err := ForEachRecord("fixtures/conntrack.txt", func(r *Record) {
			counts[r.From.Quad.Source]++
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
