package main

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A small session-only cache. Never retain an image past its HTTP freshness
// window, across account changes, or beyond the process lifetime.
const imageBudget = 16 << 20

type cachedPicture struct {
	address string
	kind    string
	data    []byte
	until   time.Time
}
type imageCache struct {
	sync.Mutex
	entries []cachedPicture
}

func (c *imageCache) lookup(s source) picture {
	if c == nil {
		return picture{}
	}
	c.Lock()
	defer c.Unlock()
	for _, p := range c.entries {
		if p.address == s.address && time.Now().Before(p.until) {
			return picture{Key: s.key, Type: p.kind, Data: p.data}
		}
	}
	return picture{}
}

func imageExpiry(h http.Header, now time.Time) time.Time {
	if len(h.Values("Set-Cookie")) != 0 || strings.Contains(h.Get("Vary"), "*") {
		return time.Time{}
	}
	maxAge := int64(-1)
	for _, directive := range strings.Split(strings.ToLower(strings.Join(h.Values("Cache-Control"), ",")), ",") {
		key, value, _ := strings.Cut(strings.TrimSpace(directive), "=")
		switch strings.TrimSpace(key) {
		case "no-cache", "no-store", "private":
			return time.Time{}
		case "max-age":
			secs, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(value), `"`), 10, 32)
			if err != nil || secs < 1 || maxAge >= 0 {
				return time.Time{}
			}
			maxAge = secs
		}
	}
	if maxAge <= 0 {
		return time.Time{}
	}
	age, _ := strconv.ParseInt(h.Get("Age"), 10, 32)
	if t, err := http.ParseTime(h.Get("Date")); err == nil {
		age = max(age, int64(now.Sub(t)/time.Second))
	}
	return now.Add(min(keepFor, time.Duration(maxAge-max(age, 0))*time.Second))
}

func (c *imageCache) put(s source, p picture, until time.Time) {
	now := time.Now()
	if c == nil || !until.After(now) || p.Type == "" || len(p.Data) == 0 || len(p.Data) > maxBody {
		return
	}
	c.Lock()
	defer c.Unlock()
	size := len(p.Data)
	entries := []cachedPicture{{s.address, p.Type, p.Data, until}}
	for _, e := range c.entries {
		if e.address != s.address && now.Before(e.until) && size+len(e.data) <= imageBudget && len(entries) < 96 {
			entries = append(entries, e)
			size += len(e.data)
		}
	}
	c.entries = entries
}

// Inline already-fetched small images with the open response. Larger
// images still travel independently so they never delay the first text.
func (v *view) includeRecent(cache *imageCache) {
	var remaining []source
	var keys []string
	budget := 384 << 10
	for _, s := range v.remote {
		p := cache.lookup(s)
		if p.Type != "" && len(p.Data) <= budget {
			budget -= len(p.Data)
			v.Images = append(v.Images, p)
		} else {
			remaining = append(remaining, s)
			keys = append(keys, s.key)
		}
	}
	v.remote = remaining
	v.Remote = keys
}
