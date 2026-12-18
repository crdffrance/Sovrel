package store

import (
	"context"
	"strings"
	"sync"
)

// MetadataCache reuses repository listings and encrypted metadata within one
// locked maintenance operation. Data packs and mutable health records are never
// cached. The caller creates it after backup publication and discards it when
// the operation ends, so verification still performs fresh remote reads.
type MetadataCache struct {
	base       Store
	mu         sync.Mutex
	objects    map[string][]byte
	lists      map[string][]string
	used, max  int
	generation uint64
}

func NewMetadataCache(base Store, maxBytes int) *MetadataCache {
	return &MetadataCache{base: base, objects: make(map[string][]byte), lists: make(map[string][]string), max: maxBytes}
}

func cacheableMetadata(key string) bool {
	return strings.HasPrefix(key, "pages/") || strings.HasPrefix(key, "indexes/") || strings.HasPrefix(key, "snapshots/") || strings.HasPrefix(key, "commits/")
}

// Versions exposes the underlying listing capability only during the
// read-only verification phase before any cleanup writes.
func (c *MetadataCache) Versions() (VersionedMetadata, bool) {
	s, ok := c.base.(VersionedMetadata)
	return s, ok
}
func (c *MetadataCache) RememberVerifiedRead(key string, data []byte) {
	// PutNew and Delete advance the generation. Never seed after a mutation.
	if cacheableMetadata(key) {
		c.addObject(key, data, 0)
	}
}
func (c *MetadataCache) reset() {
	c.mu.Lock()
	c.objects = make(map[string][]byte)
	c.lists = make(map[string][]string)
	c.used = 0
	c.generation++
	c.mu.Unlock()
}

func (c *MetadataCache) addObject(key string, data []byte, generation uint64) {
	if c.max <= 0 || len(data) > c.max/4 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation {
		return
	}
	if _, exists := c.objects[key]; exists {
		return
	}
	if c.used+len(data) > c.max {
		return
	}
	c.objects[key] = append([]byte(nil), data...)
	c.used += len(data)
}

func (c *MetadataCache) Get(ctx context.Context, key string) ([]byte, error) {
	if !cacheableMetadata(key) {
		return c.base.Get(ctx, key)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	data, found := c.objects[key]
	generation := c.generation
	if found {
		data = append([]byte(nil), data...)
	}
	c.mu.Unlock()
	if found {
		return data, nil
	}
	data, err := c.base.Get(ctx, key)
	if err == nil {
		c.addObject(key, data, generation)
	}
	return data, err
}

func listSize(keys []string) int {
	size := 16 * len(keys)
	for _, key := range keys {
		size += len(key)
	}
	return size
}

func (c *MetadataCache) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	keys, found := c.lists[prefix]
	generation := c.generation
	if found {
		keys = append([]string(nil), keys...)
	}
	c.mu.Unlock()
	if found {
		return keys, nil
	}
	keys, err := c.base.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	size := listSize(keys)
	if c.max > 0 && size <= c.max/4 {
		c.mu.Lock()
		if c.generation == generation {
			if c.used+size > c.max {
				c.objects = make(map[string][]byte)
				c.lists = make(map[string][]string)
				c.used = 0
			}
			if _, exists := c.lists[prefix]; !exists {
				c.lists[prefix] = append([]string(nil), keys...)
				c.used += size
			}
		}
		c.mu.Unlock()
	}
	return keys, nil
}

func (c *MetadataCache) PutNew(ctx context.Context, key string, data []byte) error {
	err := c.base.PutNew(ctx, key, data)
	// An immutable object's readback must always fetch the actual remote bytes,
	// even when PutNew reported that the key already existed.
	c.reset()
	return err
}

func (c *MetadataCache) Delete(ctx context.Context, key string) error {
	err := c.base.Delete(ctx, key)
	c.reset()
	return err
}
