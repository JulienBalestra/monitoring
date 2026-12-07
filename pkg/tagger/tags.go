package tagger

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

const (
	MissingTagValue = "unknown"
	keyValueJoin    = ":"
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

	//             "key"      "value"  "key:value"
	entityStore map[tagKey]map[tagValue]string

	//          "host-a"
	tagStore map[string]entityStore
)

type Tagger struct {
	store tagStore

	mu *sync.RWMutex
}

func NewTagger() *Tagger {
	return &Tagger{
		store: make(tagStore),
		mu:    &sync.RWMutex{},
	}
}

func (t *Tagger) Add(entity string, tags ...*Tag) {
	t.mu.Lock()
	entityTags, hasEntity := t.store[entity]
	if !hasEntity {
		entityTags = make(entityStore, 1)
	}
	for _, tag := range tags {
		if len(entityTags[tag.key]) > 0 {
			entityTags[tag.key][tag.value] = tag.keyValue
			continue
		}
		entityTags[tag.key] = map[tagValue]string{
			tag.value: tag.keyValue,
		}
	}
	t.store[entity] = entityTags
	t.mu.Unlock()
}

// Update any existing tag key regardless of the value
func (t *Tagger) Update(entity string, tags ...*Tag) {
	t.mu.Lock()
	entityTags, hasEntity := t.store[entity]
	if !hasEntity {
		entityTags = make(entityStore, 1)
	}
	for _, tag := range tags {
		values := entityTags[tag.key]
		if values == nil {
			entityTags[tag.key] = map[tagValue]string{
				tag.value: tag.keyValue,
			}
			continue
		}
		// collectors update the same tags at each collection: reuse the map instead of allocating one
		if len(values) == 1 && values[tag.value] == tag.keyValue {
			continue
		}
		clear(values)
		values[tag.value] = tag.keyValue
	}
	t.store[entity] = entityTags
	t.mu.Unlock()
}

func (t *Tagger) Replace(entity string, tags ...*Tag) {
	t.mu.Lock()
	entityTags := make(entityStore, 1)
	for _, tag := range tags {
		entityTags[tag.key] = map[tagValue]string{
			tag.value: tag.keyValue,
		}
	}
	t.store[entity] = entityTags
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

func (t *Tagger) GetUnstableWithDefault(entity string, defaultTags ...*Tag) []string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	// a missing entity has a nil entityTags: only the defaults are returned, with the same rules
	entityTags := t.store[entity]
	tags := make([]string, 0, len(entityTags)+len(defaultTags))
	for _, values := range entityTags {
		for _, keyValue := range values {
			tags = append(tags, keyValue)
		}
	}
	// a linear scan: there are only a few default tags, and a map would allocate on each call
	for i, d := range defaultTags {
		if len(entityTags[d.key]) > 0 || hasKey(defaultTags[i+1:], d.key) {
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

	entityTags := t.store[entity]
	// most keys have a single value
	tags := make([]string, 0, len(entityTags))
	for _, values := range entityTags {
		for _, keyValue := range values {
			tags = append(tags, keyValue)
		}
	}
	return tags
}

func (t *Tagger) GetIndexed(entity string) map[string]struct{} {
	t.mu.RLock()
	defer t.mu.RUnlock()

	tags := make(map[string]struct{})

	entityTags, ok := t.store[entity]
	if !ok {
		return tags
	}
	for tagKey := range entityTags {
		for _, keyValue := range entityTags[tagKey] {
			tags[keyValue] = struct{}{}
		}
	}
	return tags
}

func (t *Tagger) Stats() (float64, float64, float64) {
	t.mu.RLock()

	entities, keys, tags := len(t.store), 0, 0
	for _, entityTags := range t.store {
		keys += len(entityTags)
		for tagKey := range entityTags {
			tags += len(entityTags[tagKey])
		}
	}
	t.mu.RUnlock()
	return float64(entities), float64(keys), float64(tags)
}

func (t *Tagger) Print() {
	t.mu.RLock()

	b := bytes.Buffer{}
	entities, tagNumber := len(t.store), 0
	for entity, entityTags := range t.store {
		tags := make([]string, 0)
		for _, values := range entityTags {
			for _, keyValue := range values {
				tags = append(tags, keyValue)
			}
		}
		sort.Strings(tags)
		b.WriteString(fmt.Sprintf("  - %q: %q\n", entity, tags))
		tagNumber += len(tags)
	}
	t.mu.RUnlock()
	fmt.Printf("entities[%d] -> tags[%d]:\n%s", entities, tagNumber, b.String())
}
