package library

import (
	"container/list"
	"context"
	"sync"
	"time"
)

// Cache hält Werte bis zur Obergrenze maxWeight (LRU). Abgelaufene Einträge
// bleiben als Rückfall erhalten, solange Platz ist.
type Cache struct {
	ttl       time.Duration
	retry     time.Duration // Pause nach fehlgeschlagener Aktualisierung
	staleWait time.Duration // so lange wartet der TV, wenn ein alter Stand da ist
	timeout   time.Duration // Obergrenze einer Aktualisierung
	max       int
	// Final meldet Fehler, bei denen der alte Stand nicht mehr gelten darf.
	Final func(error) bool

	mu       sync.Mutex
	weight   int
	lru      *list.List // vorne: zuletzt benutzt
	entries  map[string]*list.Element
	inflight map[string]*call
}

type entry struct {
	key    string
	val    any
	weight int
	fresh  time.Time // bis dahin ohne Rückfrage gültig
}

type call struct {
	done chan struct{}
	val  any
	err  error
}

// NewCache erzeugt einen Cache.
func NewCache(ttl time.Duration, maxWeight int) *Cache {
	return &Cache{
		ttl: ttl, retry: 15 * time.Second, staleWait: 4 * time.Second, timeout: 3 * time.Minute, max: maxWeight,
		Final: func(error) bool { return false },
		lru:   list.New(), entries: map[string]*list.Element{}, inflight: map[string]*call{},
	}
}

// Get liefert den Wert zu key. fetch läuft unabhängig von ctx weiter, damit
// ein ungeduldiger TV beim nächsten Versuch das Ergebnis vorfindet.
func (c *Cache) Get(ctx context.Context, key string, fetch func(context.Context) (any, int, error)) (any, error) {
	c.mu.Lock()
	var old *entry
	if e, ok := c.entries[key]; ok {
		c.lru.MoveToFront(e)
		old = e.Value.(*entry)
		if time.Now().Before(old.fresh) {
			v := old.val
			c.mu.Unlock()
			return v, nil
		}
	}
	cl, ok := c.inflight[key]
	if !ok {
		cl = &call{done: make(chan struct{})}
		c.inflight[key] = cl
		go c.run(key, cl, fetch)
	}
	var stale any
	if old != nil {
		stale = old.val
	}
	c.mu.Unlock()

	var wait <-chan time.Time
	if old != nil {
		t := time.NewTimer(c.staleWait)
		defer t.Stop()
		wait = t.C
	}
	select {
	case <-cl.done:
		if cl.err != nil && old != nil && !c.Final(cl.err) {
			return stale, nil
		}
		return cl.val, cl.err
	case <-wait:
		return stale, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *Cache) run(key string, cl *call, fetch func(context.Context) (any, int, error)) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	v, w, err := fetch(ctx)

	c.mu.Lock()
	defer c.mu.Unlock()
	cl.val, cl.err = v, err
	delete(c.inflight, key)
	close(cl.done)
	e, exists := c.entries[key]
	switch {
	case err == nil:
		if exists {
			c.remove(e)
		}
		w = max(w, 1)
		if w > c.max {
			return
		}
		c.entries[key] = c.lru.PushFront(&entry{key, v, w, time.Now().Add(c.ttl)})
		c.weight += w
		for c.weight > c.max {
			c.remove(c.lru.Back())
		}
	case exists && c.Final(err):
		c.remove(e)
	case exists:
		// Neuer Eintrag statt Änderung: Leser halten evtl. noch den alten.
		o := e.Value.(*entry)
		e.Value = &entry{o.key, o.val, o.weight, time.Now().Add(c.retry)}
	}
}

func (c *Cache) remove(e *list.Element) {
	en := e.Value.(*entry)
	c.lru.Remove(e)
	delete(c.entries, en.key)
	c.weight -= en.weight
}
