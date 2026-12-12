package vfs

import (
	"slices"
	"strings"
	"sync"

	"telecloud-capcut/internal/cache"
	"telecloud-capcut/internal/storage"
)

// Keep only the last enumerated photo directory. Predictions never issue a
// second listing or change the order returned to Explorer.
type photoAlbum struct {
	mu     sync.Mutex
	photos []storage.Entry
	index  map[string]int
	last   string
}

func (a *photoAlbum) remember(entries []storage.Entry, local func(storage.Entry) bool) {
	var photos []storage.Entry
	for _, e := range entries {
		if !local(e) && cache.IsPhoto(e) {
			photos = append(photos, e)
		}
	}
	if len(photos) == 0 {
		return
	}
	slices.SortFunc(photos, func(x, y storage.Entry) int { return photoOrder(x.Name, y.Name) })
	index := make(map[string]int, len(photos))
	for i, e := range photos {
		index[e.Path] = i
	}
	a.mu.Lock()
	a.photos, a.index = photos, index
	a.mu.Unlock()
}

// Compare numeric runs by magnitude so IMG_9 comes before IMG_10.
func photoOrder(x, y string) int {
	a, b := strings.ToLower(x), strings.ToLower(y)
	digits := func(s string) int {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return i
	}
	for len(a) > 0 && len(b) > 0 {
		i, j := digits(a), digits(b)
		if i > 0 && j > 0 {
			m, n := strings.TrimLeft(a[:i], "0"), strings.TrimLeft(b[:j], "0")
			if len(m) != len(n) {
				return len(m) - len(n)
			}
			if m != n {
				return strings.Compare(m, n)
			}
			a, b = a[i:], b[j:]
			continue
		}
		if a[0] != b[0] {
			return int(a[0]) - int(b[0])
		}
		a, b = a[1:], b[1:]
	}
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(x, y)
}

func (a *photoAlbum) advance(e storage.Entry, sc *cache.SmartCache) {
	a.mu.Lock()
	defer a.mu.Unlock()
	i, ok := a.index[e.Path]
	if !ok || a.photos[i].ID != e.ID || a.photos[i].ETag != e.ETag || a.last == e.Path {
		return
	}
	next := i + 1
	if prev, seen := a.index[a.last]; seen && prev == i+1 {
		next = i - 1
	}
	a.last = e.Path
	if next >= 0 && next < len(a.photos) {
		sc.WarmPhoto(a.photos[next])
	} else {
		sc.WarmPhoto(storage.Entry{})
	}
}
