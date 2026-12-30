// Package dns implements krushnet's filtering DNS forwarder.
package dns

import (
	"container/list"
	"strconv"
	"strings"
	"sync"
	"time"

	mdns "github.com/miekg/dns"
)

const (
	maxCacheTTL      = 24 * time.Hour
	negativeFallback = 60 * time.Second
)

type cacheEntry struct {
	key     string
	msg     *mdns.Msg
	stored  time.Time
	expires time.Time
}

// Cache is an LRU of upstream responses that honors record TTLs.
type Cache struct {
	mu  sync.Mutex
	max int
	ll  *list.List
	m   map[string]*list.Element
}

func NewCache(max int) *Cache {
	if max <= 0 {
		max = 10000
	}
	return &Cache{max: max, ll: list.New(), m: map[string]*list.Element{}}
}

func cacheKey(r *mdns.Msg) string {
	q := r.Question[0]
	var b strings.Builder
	b.WriteString(strings.ToLower(q.Name))
	b.WriteByte('/')
	b.WriteString(strconv.Itoa(int(q.Qtype)))
	b.WriteByte('/')
	b.WriteString(strconv.Itoa(int(q.Qclass)))
	if o := r.IsEdns0(); o != nil && o.Do() {
		b.WriteString("/do")
	}
	if r.CheckingDisabled {
		b.WriteString("/cd")
	}
	return b.String()
}

// Get returns a copy of the cached reply for r with TTLs aged, or nil.
func (c *Cache) Get(r *mdns.Msg, now time.Time) *mdns.Msg {
	key := cacheKey(r)
	c.mu.Lock()
	el, ok := c.m[key]
	if !ok {
		c.mu.Unlock()
		return nil
	}
	ent := el.Value.(*cacheEntry)
	if !now.Before(ent.expires) {
		c.ll.Remove(el)
		delete(c.m, key)
		c.mu.Unlock()
		return nil
	}
	c.ll.MoveToFront(el)
	msg := ent.msg.Copy()
	elapsed := uint32(now.Sub(ent.stored) / time.Second)
	c.mu.Unlock()

	msg.Id = r.Id
	for _, sec := range [][]mdns.RR{msg.Answer, msg.Ns, msg.Extra} {
		for _, rr := range sec {
			if rr.Header().Rrtype == mdns.TypeOPT {
				continue
			}
			h := rr.Header()
			if h.Ttl > elapsed {
				h.Ttl -= elapsed
			} else {
				h.Ttl = 0
			}
		}
	}
	return msg
}

// Set stores resp as the answer to r if it is cacheable.
func (c *Cache) Set(r, resp *mdns.Msg, now time.Time) {
	ttl, ok := cacheTTL(resp)
	if !ok {
		return
	}
	key := cacheKey(r)
	ent := &cacheEntry{key: key, msg: resp.Copy(), stored: now, expires: now.Add(ttl)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[key]; ok {
		el.Value = ent
		c.ll.MoveToFront(el)
		return
	}
	c.m[key] = c.ll.PushFront(ent)
	for c.ll.Len() > c.max {
		last := c.ll.Back()
		c.ll.Remove(last)
		delete(c.m, last.Value.(*cacheEntry).key)
	}
}

func (c *Cache) Flush() {
	c.mu.Lock()
	c.ll.Init()
	c.m = map[string]*list.Element{}
	c.mu.Unlock()
}

func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

func cacheTTL(resp *mdns.Msg) (time.Duration, bool) {
	if resp == nil || resp.Truncated {
		return 0, false
	}
	if resp.Rcode != mdns.RcodeSuccess && resp.Rcode != mdns.RcodeNameError {
		return 0, false
	}
	negative := resp.Rcode == mdns.RcodeNameError || len(resp.Answer) == 0
	var min uint32
	found := false
	consider := func(v uint32) {
		if !found || v < min {
			min, found = v, true
		}
	}
	if negative {
		for _, rr := range resp.Ns {
			if soa, ok := rr.(*mdns.SOA); ok {
				consider(soa.Hdr.Ttl)
				consider(soa.Minttl)
			}
		}
		if !found {
			return negativeFallback, true
		}
	} else {
		for _, sec := range [][]mdns.RR{resp.Answer, resp.Ns} {
			for _, rr := range sec {
				consider(rr.Header().Ttl)
			}
		}
	}
	if min == 0 {
		return 0, false
	}
	ttl := time.Duration(min) * time.Second
	if ttl > maxCacheTTL {
		ttl = maxCacheTTL
	}
	return ttl, true
}
