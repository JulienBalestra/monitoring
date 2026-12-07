package tagger

import (
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

const (
	entity   = "some-host"
	noEntity = "another-host"
)

func TestNewTagger(t *testing.T) {
	for desc, tc := range map[string]struct {
		taggerInit func(tagger *Tagger)
		exp        []string
	}{
		"emptyInit": {
			taggerInit: func(tagger *Tagger) {
			},
			exp: []string{},
		},
		"oneInit": {
			taggerInit: func(tagger *Tagger) {
				tagger.Add(entity, NewTagUnsafe("1", "1"))
			},
			exp: []string{"1:1"},
		},
	} {
		t.Run(desc, func(t *testing.T) {
			tagger := NewTagger()
			tc.taggerInit(tagger)
			assert.Equal(t, tc.exp, tagger.Get(entity))
		})
	}
}

func TestGetWithDefault(t *testing.T) {
	for desc, tc := range map[string]struct {
		tags        []*Tag
		getWithtags []*Tag

		exp         []string
		expNoEntity []string
	}{
		"empty": {
			[]*Tag{},
			[]*Tag{},
			[]string{},
			[]string{},
		},
		"1:1": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
			},
			[]*Tag{
				NewTagUnsafe("1", "2"),
			},
			[]string{
				"1:1",
			},
			[]string{
				"1:2",
			},
		},
		"1:1 2:2": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
			},
			[]*Tag{
				NewTagUnsafe("2", "2"),
			},
			[]string{
				"1:1",
				"2:2",
			},
			[]string{
				"2:2",
			},
		},
		"1:1 2:2 2:2": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
			},
			[]*Tag{
				NewTagUnsafe("2", "2"),
				NewTagUnsafe("2", "2"),
			},
			[]string{
				"1:1",
				"2:2",
			},
			// like for a known entity, a default key is only added once
			[]string{
				"2:2",
			},
		},
		"1:1 2:2 3:3": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
			},
			[]*Tag{
				NewTagUnsafe("2", "2"),
				NewTagUnsafe("3", "3"),
			},
			[]string{
				"1:1",
				"2:2",
				"3:3",
			},
			[]string{
				"2:2",
				"3:3",
			},
		},
	} {
		t.Run(desc, func(t *testing.T) {
			tagger := NewTagger()
			tagger.Add(entity, tc.tags...)

			result := tagger.GetWithDefault(entity, tc.getWithtags...)
			assert.Equal(t, tc.exp, result)

			result = tagger.GetWithDefault(noEntity, tc.getWithtags...)
			assert.Equal(t, tc.expNoEntity, result)
		})
	}
}

func TestGetIndexed(t *testing.T) {
	for desc, tc := range map[string]struct {
		tags []*Tag

		exp map[string]struct{}
	}{
		"empty": {
			[]*Tag{},
			map[string]struct{}{},
		},
		"1:1": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
			},
			map[string]struct{}{
				"1:1": {},
			},
		},
		"1:1 2:2": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
				NewTagUnsafe("1", "2"),
				NewTagUnsafe("2", "2"),
			},
			map[string]struct{}{
				"1:1": {},
				"1:2": {},
				"2:2": {},
			},
		},
	} {
		t.Run(desc, func(t *testing.T) {
			tagger := NewTagger()
			tagger.Add(entity, tc.tags...)

			result := tagger.GetIndexed(entity)
			assert.Equal(t, tc.exp, result)

			result = tagger.GetIndexed(noEntity)
			assert.Equal(t, map[string]struct{}{}, result)
		})
	}
}

func TestUpdate(t *testing.T) {
	for desc, tc := range map[string]struct {
		tags []*Tag
		exp  []string
	}{
		"empty": {
			[]*Tag{},
			[]string{},
		},
		"1:1": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
			},
			[]string{
				"1:1",
			},
		},
		"1:1 1:2 2:2": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
				NewTagUnsafe("1", "2"),
				NewTagUnsafe("2", "2"),
			},
			[]string{
				"1:2",
				"2:2",
			},
		},
	} {
		t.Run(desc, func(t *testing.T) {
			tagger := NewTagger()
			tagger.Update(entity, tc.tags...)
			result := tagger.Get(entity)
			assert.Equal(t, tc.exp, result)
			tagger.Update(entity)
			assert.Equal(t, tc.exp, result)
			tagger.Update(entity, []*Tag{}...)
			assert.Equal(t, tc.exp, result)
		})
	}
}

func TestReplace(t *testing.T) {
	for desc, tc := range map[string]struct {
		tags []*Tag
		exp  []string
	}{
		"empty": {
			[]*Tag{},
			[]string{},
		},
		"1:1": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
			},
			[]string{
				"1:1",
			},
		},
		"1:1 1:2 2:2": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
				NewTagUnsafe("1", "2"),
				NewTagUnsafe("2", "2"),
			},
			[]string{
				"1:2",
				"2:2",
			},
		},
	} {
		t.Run(desc, func(t *testing.T) {
			tagger := NewTagger()
			tagger.Replace(entity, tc.tags...)
			result := tagger.Get(entity)
			assert.Equal(t, tc.exp, result)

			tagger.Replace(entity)
			result = tagger.Get(entity)
			assert.Equal(t, []string{}, result)

			tagger.Replace(entity, []*Tag{}...)
			result = tagger.Get(entity)
			assert.Equal(t, []string{}, result)

			tagger.Replace(entity, tc.tags...)
			result = tagger.Get(entity)
			assert.Equal(t, tc.exp, result)
		})
	}
}

func TestAdd(t *testing.T) {
	for desc, tc := range map[string]struct {
		tags []*Tag
		exp  []string
	}{
		"empty": {
			[]*Tag{},
			[]string{},
		},
		"1:1": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
			},
			[]string{
				"1:1",
			},
		},
		"1:1 1:2 2:2": {
			[]*Tag{
				NewTagUnsafe("1", "1"),
				NewTagUnsafe("1", "2"),
				NewTagUnsafe("2", "2"),
			},
			[]string{
				"1:1",
				"1:2",
				"2:2",
			},
		},
	} {
		t.Run(desc, func(t *testing.T) {
			tagger := NewTagger()
			tagger.Add(entity, tc.tags...)
			result := tagger.Get(entity)
			assert.Equal(t, tc.exp, result)

			tagger.Add(entity)
			result = tagger.Get(entity)
			assert.Equal(t, tc.exp, result)

			tagger.Add(entity, []*Tag{}...)
			result = tagger.Get(entity)
			assert.Equal(t, tc.exp, result)

			tagger.Add(entity, tc.tags...)
			result = tagger.Get(entity)
			assert.Equal(t, tc.exp, result)
		})
	}
}

func TestCreateTags(t *testing.T) {
	for desc, tc := range map[string]struct {
		tagStrings []string
		expTags    []*Tag
		hasError   bool
	}{
		"error missing value": {
			[]string{"1:"},
			[]*Tag{},
			true,
		},
		"error empty": {
			[]string{""},
			[]*Tag{},
			true,
		},
		"error 2nd empty": {
			[]string{"1:1", ""},
			[]*Tag{},
			true,
		},
		"error empty key": {
			[]string{":1"},
			[]*Tag{},
			true,
		},
		"error 1st empty": {
			[]string{"", "1:1"},
			[]*Tag{},
			true,
		},
		"1:1": {
			[]string{"1:1"},
			[]*Tag{
				{
					key:      "1",
					value:    "1",
					keyValue: "1:1",
				},
			},
			false,
		},
		"1:1 * 2": {
			[]string{"1:1", "1:1"},
			[]*Tag{
				{
					key:      "1",
					value:    "1",
					keyValue: "1:1",
				},
				{
					key:      "1",
					value:    "1",
					keyValue: "1:1",
				},
			},
			false,
		},
		"1:1 2:2": {
			[]string{"1:1", "2:2"},
			[]*Tag{
				{
					key:      "1",
					value:    "1",
					keyValue: "1:1",
				},
				{
					key:      "2",
					value:    "2",
					keyValue: "2:2",
				},
			},
			false,
		},
		"1:1 1:2": {
			[]string{"1:1", "1:2"},
			[]*Tag{
				{
					key:      "1",
					value:    "1",
					keyValue: "1:1",
				},
				{
					key:      "1",
					value:    "2",
					keyValue: "1:2",
				},
			},
			false,
		},
	} {
		t.Run(desc, func(t *testing.T) {
			tags, err := CreateTags(tc.tagStrings...)
			if tc.hasError {
				assert.Error(t, err)
				return
			}
			assert.Equal(t, tc.expTags, tags)
		})
	}
}

func TestNewTag(t *testing.T) {
	for desc, tc := range map[string]struct {
		key   string
		value string

		exTag    *Tag
		hasError bool
	}{
		"1:1": {
			"1",
			"1",
			&Tag{
				"1",
				"1",
				"1:1",
			},
			false,
		},
		"1:": {
			"1",
			"",
			nil,
			true,
		},
		":1": {
			"",
			"1",
			nil,
			true,
		},
		":": {
			"",
			"",
			nil,
			true,
		},
	} {
		t.Run(desc, func(t *testing.T) {
			tag, err := NewTag(tc.key, tc.value)
			if tc.hasError {
				assert.Error(t, err)
			}
			assert.Equal(t, tc.exTag, tag)
		})
	}
}

func TestGetUnstableWithDefault(t *testing.T) {
	tagger := NewTagger()
	tagger.Update("192.168.1.1", NewTagUnsafe("lease", "laptop"), NewTagUnsafe("mac", "aa-bb-cc-dd-ee-ff"))
	leaseDefault := NewTagUnsafe("lease", MissingTagValue)
	deviceDefault := NewTagUnsafe("device", MissingTagValue)

	for name, tc := range map[string]struct {
		entity   string
		defaults []*Tag
		exp      []string
	}{
		"missing entity": {
			entity:   "192.168.1.2",
			defaults: []*Tag{leaseDefault, deviceDefault},
			exp:      []string{"device:unknown", "lease:unknown"},
		},
		"missing entity without default": {
			entity: "192.168.1.2",
			exp:    []string{},
		},
		"entity key overrides the default": {
			entity:   "192.168.1.1",
			defaults: []*Tag{leaseDefault},
			exp:      []string{"lease:laptop", "mac:aa-bb-cc-dd-ee-ff"},
		},
		"default for a missing key": {
			entity:   "192.168.1.1",
			defaults: []*Tag{leaseDefault, deviceDefault},
			exp:      []string{"device:unknown", "lease:laptop", "mac:aa-bb-cc-dd-ee-ff"},
		},
		"missing entity last default of a key wins": {
			entity:   "192.168.1.2",
			defaults: []*Tag{deviceDefault, NewTagUnsafe("device", "br0")},
			exp:      []string{"device:br0"},
		},
		"last default of a key wins": {
			entity:   "192.168.1.1",
			defaults: []*Tag{deviceDefault, NewTagUnsafe("device", "br0")},
			exp:      []string{"device:br0", "lease:laptop", "mac:aa-bb-cc-dd-ee-ff"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tags := tagger.GetUnstableWithDefault(tc.entity, tc.defaults...)
			sort.Strings(tags)
			assert.Equal(t, tc.exp, tags)
		})
	}
}

func BenchmarkGetUnstableWithDefault(b *testing.B) {
	tagger := NewTagger()
	tagger.Update("192.168.1.1", NewTagUnsafe("lease", "laptop"), NewTagUnsafe("mac", "aa-bb-cc-dd-ee-ff"), NewTagUnsafe("vendor", "apple"))
	leaseDefault, deviceDefault := NewTagUnsafe("lease", MissingTagValue), NewTagUnsafe("device", MissingTagValue)
	b.ReportAllocs()
	for b.Loop() {
		_ = tagger.GetUnstableWithDefault("192.168.1.1", leaseDefault, deviceDefault)
	}
}

func TestUpdateReusesValues(t *testing.T) {
	tagger := NewTagger()
	tagger.Add("e", NewTagUnsafe("lease", "a"), NewTagUnsafe("lease", "b"))
	tagger.Update("e", NewTagUnsafe("lease", "c"))
	assert.Equal(t, []string{"lease:c"}, tagger.Get("e"))
	tagger.Update("e", NewTagUnsafe("lease", "c"), NewTagUnsafe("lease", "d"))
	assert.Equal(t, []string{"lease:d"}, tagger.Get("e"))

	lease, mac := NewTagUnsafe("lease", "laptop"), NewTagUnsafe("mac", "aa-bb-cc-dd-ee-ff")
	tagger.Update("f", lease, mac)
	allocs := testing.AllocsPerRun(100, func() {
		tagger.Update("f", lease, mac)
	})
	assert.Zero(t, allocs)
}

func BenchmarkTaggerUpdate(b *testing.B) {
	tagger := NewTagger()
	tags := []*Tag{NewTagUnsafe("lease", "laptop"), NewTagUnsafe("mac", "aa-bb-cc-dd-ee-ff"), NewTagUnsafe("vendor", "apple")}
	b.ReportAllocs()
	for b.Loop() {
		tagger.Update("192.168.1.1", tags...)
	}
}

func BenchmarkGetUnstable(b *testing.B) {
	tagger := NewTagger()
	tagger.Update("192.168.1.1", NewTagUnsafe("lease", "laptop"), NewTagUnsafe("mac", "aa-bb-cc-dd-ee-ff"), NewTagUnsafe("vendor", "apple"))
	b.ReportAllocs()
	for b.Loop() {
		_ = tagger.GetUnstable("192.168.1.1")
	}
}

// BenchmarkTaggerMemory reports the heap kept per entity, for ARP-like entities with 3 tags.
func BenchmarkTaggerMemory(b *testing.B) {
	const entities = 10000
	tags := make([][]*Tag, entities)
	names := make([]string, entities)
	for i := range tags {
		names[i] = "192.168." + strconv.Itoa(i/256) + "." + strconv.Itoa(i%256)
		tags[i] = []*Tag{
			NewTagUnsafe("mac", fmt.Sprintf("aa-bb-cc-dd-%02x-%02x", i/256, i%256)),
			NewTagUnsafe("device", "br0"),
			NewTagUnsafe("vendor", "apple"),
		}
	}
	var perEntity float64
	for b.Loop() {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		tagger := NewTagger()
		for i := range names {
			tagger.Update(names[i], tags[i]...)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		perEntity = float64(after.HeapAlloc-before.HeapAlloc) / entities
		runtime.KeepAlive(tagger)
	}
	b.ReportMetric(perEntity, "B/entity")
}

func TestStats(t *testing.T) {
	tagger := NewTagger()
	tagger.Add("a", NewTagUnsafe("lease", "x"), NewTagUnsafe("lease", "y"), NewTagUnsafe("lease", "y"), NewTagUnsafe("mac", "m"))
	tagger.Replace("b", NewTagUnsafe("vendor", "v1"), NewTagUnsafe("vendor", "v2"))
	tagger.Update("c")
	entities, keys, tags := tagger.Stats()
	assert.Equal(t, 3., entities)
	assert.Equal(t, 3., keys)
	assert.Equal(t, 4., tags)
	assert.Equal(t, []string{"vendor:v2"}, tagger.Get("b"))
	assert.Equal(t, []string{}, tagger.Get("c"))

	// the other values of the key are removed, the other keys keep their order
	tagger.Add("a", NewTagUnsafe("device", "br0"), NewTagUnsafe("lease", "z"))
	tagger.Update("a", NewTagUnsafe("lease", "w"))
	assert.Equal(t, []string{"lease:w", "mac:m", "device:br0"}, tagger.GetUnstable("a"))
}

// elapse moves the last sweep of the tagger d back in time, like if d had elapsed.
func elapse(t *Tagger, d time.Duration) {
	t.sweep = t.sweep.Add(-d)
}

func TestPurge(t *testing.T) {
	const maxAge = 4 * time.Hour // a sweep every hour
	tagger := NewTagger()
	lease := NewTagUnsafe("lease", "laptop")
	for _, name := range []string{"written", "read", "added", "idle", "stats"} {
		tagger.Update(name, lease)
	}
	// a sweep waits for maxAge/4 since the previous one
	assert.Zero(t, tagger.Purge(maxAge))
	assert.Zero(t, tagger.generation.Load())

	purges := func(hours int) (purged []int) {
		for range hours {
			elapse(tagger, time.Hour)
			purged = append(purged, tagger.Purge(maxAge))
		}
		return purged
	}
	assert.Equal(t, []int{0}, purges(1))
	tagger.Update("written", lease)
	_ = tagger.GetUnstableWithDefault("read", lease)
	tagger.Add("added", lease)
	_ = tagger.GetUnstable("missing")
	_, _, _ = tagger.Stats()

	// idle and stats were last seen before the first sweep: they are removed at the 5th, 5h later
	assert.Equal(t, []int{0, 0, 0, 2}, purges(4))
	assert.Empty(t, tagger.GetUnstable("idle"))
	assert.Empty(t, tagger.GetUnstable("stats"))
	entities, _, _ := tagger.Stats()
	assert.Equal(t, 3., entities)
	// the others were seen right after the first sweep
	assert.Equal(t, []int{3}, purges(1))
	entities, keys, tags := tagger.Stats()
	assert.Zero(t, entities+keys+tags)

	// a purged entity comes back with its next update
	tagger.Update("idle", lease)
	assert.Equal(t, []string{"lease:laptop"}, tagger.Get("idle"))
}

// An entity seen just before a purge is never removed, however long since the previous purge or NewTagger.
func TestPurgeKeepsTheEntitiesJustSeen(t *testing.T) {
	tagger := NewTagger()
	lease := NewTagUnsafe("lease", "laptop")
	tagger.Update("a", lease)
	for range 10 {
		elapse(tagger, 48*time.Hour)
		_ = tagger.GetUnstable("a")
		assert.Zero(t, tagger.Purge(time.Hour))
	}
	assert.Equal(t, []string{"lease:laptop"}, tagger.Get("a"))
	// left alone, it is removed by the 5th purge
	var purged []int
	for range 5 {
		elapse(tagger, 48*time.Hour)
		purged = append(purged, tagger.Purge(time.Hour))
	}
	assert.Equal(t, []int{0, 0, 0, 0, 1}, purged)
}

func TestPurgeConcurrently(t *testing.T) {
	tagger := NewTagger()
	lease := NewTagUnsafe("lease", "laptop")
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := strconv.Itoa(i)
			for range 1000 {
				tagger.Update(name, lease)
				_ = tagger.GetUnstable(name)
				_ = tagger.GetIndexed(name)
			}
		}()
	}
	for range 100 {
		elapse(tagger, time.Second)
		tagger.Purge(time.Second)
	}
	wg.Wait()
}
