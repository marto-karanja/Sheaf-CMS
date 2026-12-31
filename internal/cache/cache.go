// Package cache is the in-memory page cache: an LRU of rendered responses
// with a byte cap shared by all sites.
package cache

import (
	"container/list"
	"sync"
)

// Item is a cached response.
type Item struct {
	Status      int
	Body        []byte
	ContentType string
	ETag        string
	Location    string // for redirects
	Gen         int64  // site generation the item was rendered at
}

func (it *Item) size() int64 {
	return int64(len(it.Body) + len(it.ContentType) + len(it.ETag) + len(it.Location) + 64)
}

type entry struct {
	key  string
	item *Item
}

// Cache is a size-capped LRU, safe for concurrent use.
type Cache struct {
	mu   sync.Mutex
	max  int64
	size int64
	ll   *list.List
	m    map[string]*list.Element

	hits, misses int64
}

// New returns a cache holding at most maxBytes.
func New(maxBytes int64) *Cache {
	return &Cache{max: maxBytes, ll: list.New(), m: map[string]*list.Element{}}
}

// Get returns the item for key if it was rendered at generation gen.
func (c *Cache) Get(key string, gen int64) (*Item, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.m[key]
	if !ok {
		c.misses++
		return nil, false
	}
	it := el.Value.(*entry).item
	if it.Gen != gen {
		c.remove(el)
		c.misses++
		return nil, false
	}
	c.ll.MoveToFront(el)
	c.hits++
	return it, true
}

// Put stores an item, evicting the least recently used ones over the cap.
func (c *Cache) Put(key string, it *Item) {
	if it.size() > c.max/8 {
		return // never let one response take over the cache
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[key]; ok {
		c.remove(el)
	}
	el := c.ll.PushFront(&entry{key, it})
	c.m[key] = el
	c.size += it.size()
	for c.size > c.max {
		c.remove(c.ll.Back())
	}
}

func (c *Cache) remove(el *list.Element) {
	e := el.Value.(*entry)
	c.ll.Remove(el)
	delete(c.m, e.key)
	c.size -= e.item.size()
}

// Stats returns entries, bytes, hits and misses.
func (c *Cache) Stats() (entries int, bytes, hits, misses int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len(), c.size, c.hits, c.misses
}
