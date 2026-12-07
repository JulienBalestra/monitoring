package tagger

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MissingTagValue = "unknown"
	keyValueJoin    = ":"

	// DefaultMaxAge is the idle time after which Purge removes an entity in the monitoring daemon.
	DefaultMaxAge = time.Hour * 12
)

// Tag should be created with CreateTags/NewTag to be safe
type Tag struct {
	key      tagKey
	value    tagValue
	keyValue string
}

func (t *Tag) String() string {
	return t.keyValue
}

/*

Add "entity" -> "keyOne" -> "valueOne" -> "keyOne:valueOne"
Add "entity" -> "keyOne" -> "valueTwo" -> "keyOne:valueTwo"
with the same entity/key we have the following tags "keyOne:valueOne", "keyOne:valueTwo"

Update "entity" -> "keyOne" -> "valueThree" -> "keyOne:valueThree"
with the same entity/key we have the updated following tags "keyOne:valueThree"
*/

func NewTagUnsafe(key, value string) *Tag {
	return &Tag{
		key:      tagKey(key),
		value:    tagValue(value),
		keyValue: key + keyValueJoin + value,
	}
}

func NewTag(key, value string) (*Tag, error) {
	if key == "" {
		return nil, errors.New("empty key")
	}
	if value == "" {
		return nil, errors.New("empty value")
	}
	return &Tag{
		key:      tagKey(key),
		value:    tagValue(value),
		keyValue: key + keyValueJoin + value,
	}, nil
}

func CreateTags(s ...string) ([]*Tag, error) {
	var tags []*Tag
	for _, t := range s {
		index := strings.Index(t, keyValueJoin)
		// like NewTag: the key and the value must not be empty
		if index <= 0 || index+1 >= len(t) {
			return tags, errors.New("invalid tag: " + t)
		}
		tags = append(tags, NewTagUnsafe(t[:index], t[index+1:]))
	}
	return tags, nil
}

type (
	tagKey   string
	tagValue string

	//          "host-a"
	tagStore map[string]*entityTags
)

// entityTags holds the tags of an entity in a short slice: most entities have a few keys with a single value,
// a map per key cost about 1.3KB per entity.
type entityTags struct {
	tags []entry
	// seen is the clock of the tagger when the entity was last written or read, for Purge
	seen atomic.Int64
}

// entry is a tag of an entity: a key can have several entries, one per value, with Add.
type entry struct {
	// key is the beginning of keyValue: the entry keeps a single string alive
	key      tagKey
	keyValue string
}

func newEntry(tag *Tag) entry {
	return entry{
		key:      tagKey(tag.keyValue[:len(tag.key)]),
		keyValue: tag.keyValue,
	}
}

func hasEntryKey(entries []entry, key tagKey) bool {
	for i := range entries {
		if entries[i].key == key {
			return true
		}
	}
	return false
}

func (e *entityTags) add(tag *Tag) {
	for i := range e.tags {
		if e.tags[i].key == tag.key && e.tags[i].keyValue == tag.keyValue {
			return
		}
	}
	e.tags = append(e.tags, newEntry(tag))
}

// update sets the single value of the key of tag: the other values of the key are removed.
func (e *entityTags) update(tag *Tag) {
	i := 0
	for i < len(e.tags) && e.tags[i].key != tag.key {
		i++
	}
	if i == len(e.tags) {
		e.tags = append(e.tags, newEntry(tag))
		return
	}
	// collectors update the same tags at each collection: nothing changes, nothing allocates
	if e.tags[i].keyValue != tag.keyValue {
		e.tags[i] = newEntry(tag)
	}
	// the other values of the key, from Add
	w := i + 1
	for j := i + 1; j < len(e.tags); j++ {
		if e.tags[j].key == tag.key {
			continue
		}
		e.tags[w] = e.tags[j]
		w++
	}
	clear(e.tags[w:])
	e.tags = e.tags[:w]
}

type Tagger struct {
	store tagStore

	mu *sync.RWMutex

	// start is the monotonic origin of clock: the wall clock jumps when a router syncs it with NTP
	start time.Time
	// clock is the number of seconds since start, advanced by Purge only:
	// the reads mark their entity without reading the time
	clock atomic.Int64
}

func NewTagger() *Tagger {
	return &Tagger{
		store: make(tagStore),
		mu:    &sync.RWMutex{},
		start: time.Now(),
	}
}

// touch marks e as seen now, with t.mu read or write locked.
func (t *Tagger) touch(e *entityTags) {
	c := t.clock.Load()
	// most entities are read many times between two purges: write the cache line once
	if e.seen.Load() != c {
		e.seen.Store(c)
	}
}

// getOrCreate returns the entity, created with room for n tags if missing, marked as seen, with t.mu locked.
func (t *Tagger) getOrCreate(name string, n int) *entityTags {
	e := t.store[name]
	if e == nil {
		e = &entityTags{tags: make([]entry, 0, n)}
		t.store[name] = e
	}
	t.touch(e)
	return e
}

// Purge removes the entities neither written nor read for more than maxAge, and returns how many it removed.
// Without Purge, the tagger keeps every entity it has been given: each IP, MAC or DNS client ever seen.
// The idle time is measured with a clock that only Purge advances: called every period,
// it removes an entity idle for maxAge, give or take a period.
func (t *Tagger) Purge(maxAge time.Duration) int {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := int64(time.Since(t.start) / time.Second)
	t.clock.Store(now)
	maxAgeSeconds := int64(maxAge / time.Second)
	purged := 0
	for name, e := range t.store {
		if now-e.seen.Load() > maxAgeSeconds {
			delete(t.store, name)
			purged++
		}
	}
	return purged
}

func (t *Tagger) Add(entity string, tags ...*Tag) {
	t.mu.Lock()
	e := t.getOrCreate(entity, len(tags))
	for _, tag := range tags {
		e.add(tag)
	}
	t.mu.Unlock()
}

// Update any existing tag key regardless of the value
func (t *Tagger) Update(entity string, tags ...*Tag) {
	t.mu.Lock()
	e := t.getOrCreate(entity, len(tags))
	for _, tag := range tags {
		e.update(tag)
	}
	t.mu.Unlock()
}

// Replace the tags of the entity: like Update, the last tag of a key wins.
func (t *Tagger) Replace(entity string, tags ...*Tag) {
	t.mu.Lock()
	e := t.getOrCreate(entity, 0)
	e.tags = make([]entry, 0, len(tags))
	for _, tag := range tags {
		e.update(tag)
	}
	t.mu.Unlock()
}

func (t *Tagger) Get(entity string) []string {
	tags := t.GetUnstable(entity)
	sort.Strings(tags)
	return tags
}

func (t *Tagger) GetWithDefault(entity string, defaultTags ...*Tag) []string {
	tags := t.GetUnstableWithDefault(entity, defaultTags...)
	sort.Strings(tags)
	return tags
}

// entries returns the tags of the entity, nil if it's missing, and marks it as seen, with t.mu read locked.
func (t *Tagger) entries(entity string) []entry {
	e := t.store[entity]
	if e == nil {
		return nil
	}
	t.touch(e)
	return e.tags
}

func (t *Tagger) GetUnstableWithDefault(entity string, defaultTags ...*Tag) []string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	// a missing entity has no entries: only the defaults are returned, with the same rules
	entries := t.entries(entity)
	tags := make([]string, 0, len(entries)+len(defaultTags))
	for i := range entries {
		tags = append(tags, entries[i].keyValue)
	}
	// a linear scan: there are only a few default tags, and a map would allocate on each call
	for i, d := range defaultTags {
		if hasEntryKey(entries, d.key) || hasKey(defaultTags[i+1:], d.key) {
			// the entity has this key, or a later default tag overrides it
			continue
		}
		tags = append(tags, d.keyValue)
	}
	return tags
}

func hasKey(tags []*Tag, key tagKey) bool {
	for _, t := range tags {
		if t.key == key {
			return true
		}
	}
	return false
}

func (t *Tagger) GetUnstable(entity string) []string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	entries := t.entries(entity)
	tags := make([]string, len(entries))
	for i := range entries {
		tags[i] = entries[i].keyValue
	}
	return tags
}

func (t *Tagger) GetIndexed(entity string) map[string]struct{} {
	t.mu.RLock()
	defer t.mu.RUnlock()

	entries := t.entries(entity)
	tags := make(map[string]struct{}, len(entries))
	for i := range entries {
		tags[entries[i].keyValue] = struct{}{}
	}
	return tags
}

// Stats returns the number of entities, of keys and of tags.
func (t *Tagger) Stats() (float64, float64, float64) {
	t.mu.RLock()

	entities, keys, tags := len(t.store), 0, 0
	for _, e := range t.store {
		for i := range e.tags {
			if !hasEntryKey(e.tags[:i], e.tags[i].key) {
				keys++
			}
		}
		tags += len(e.tags)
	}
	t.mu.RUnlock()
	return float64(entities), float64(keys), float64(tags)
}

func (t *Tagger) Print() {
	t.mu.RLock()

	b := bytes.Buffer{}
	entities, tagNumber := len(t.store), 0
	for name, e := range t.store {
		tags := make([]string, len(e.tags))
		for i := range e.tags {
			tags[i] = e.tags[i].keyValue
		}
		sort.Strings(tags)
		b.WriteString(fmt.Sprintf("  - %q: %q\n", name, tags))
		tagNumber += len(tags)
	}
	t.mu.RUnlock()
	fmt.Printf("entities[%d] -> tags[%d]:\n%s", entities, tagNumber, b.String())
}
