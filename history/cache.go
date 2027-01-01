package history

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

type Cache struct {
	mu   sync.Mutex
	days map[string]cachedDay
}

type cachedDay struct {
	size     int64
	modified time.Time
	runs     []Run
}

func (c *Cache) read(path string) ([]Run, error) {
	if c == nil {
		return readFile(path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return readFile(path)
	}
	c.mu.Lock()
	day, ok := c.days[path]
	c.mu.Unlock()
	if ok && day.size == info.Size() && day.modified.Equal(info.ModTime()) {
		return day.runs, nil
	}
	runs, err := readFile(path)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.days == nil {
		c.days = map[string]cachedDay{}
	}
	c.days[path] = cachedDay{size: info.Size(), modified: info.ModTime(), runs: runs}
	return runs, nil
}

func (c *Cache) keep(dir string, files []dayFile) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for path := range c.days {
		if filepath.Dir(path) == filepath.Clean(dir) && !slices.ContainsFunc(files, func(f dayFile) bool { return f.path == path }) {
			delete(c.days, path)
		}
	}
}
