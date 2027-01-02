// Package catalog keeps one record per model and dataset, so that both can be
// described, found and fetched through one interface.
package catalog

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Kind says whether an entry is a model or a dataset.
type Kind string

const (
	KindModel   Kind = "model"
	KindDataset Kind = "dataset"
)

// File is one downloadable file of an entry.
type File struct {
	Path   string `json:"path"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// Entry describes one model or dataset in the catalog.
type Entry struct {
	Name        string    `json:"name"`
	Kind        Kind      `json:"kind"`
	Description string    `json:"description,omitempty"`
	Provider    string    `json:"provider,omitempty"`
	Source      string    `json:"source,omitempty"`
	Licence     string    `json:"licence,omitempty"`
	Size        int64     `json:"size,omitempty"`
	Files       []File    `json:"files,omitempty"`
	Tags        []string  `json:"tags,omitempty"`
	AddedBy     string    `json:"added_by,omitempty"`
	Added       time.Time `json:"added"`
}

// Provider knows how to resolve a reference into files and describe it.
type Provider interface {
	Name() string
	Resolve(ctx context.Context, ref string) ([]File, error)
	Describe(ctx context.Context, ref string) (*Entry, error)
}

var providers = struct {
	sync.RWMutex
	all map[string]Provider
}{all: map[string]Provider{}}

// Register adds p under its name. A later registration under the same name wins.
func Register(p Provider) {
	if p == nil {
		return
	}
	providers.Lock()
	defer providers.Unlock()
	providers.all[p.Name()] = p
}

// Get returns the provider registered under name.
func Get(name string) (Provider, bool) {
	providers.RLock()
	defer providers.RUnlock()
	p, ok := providers.all[name]
	return p, ok
}

// stateDir is ~/.local/state/rlock, where rlock keeps its state.
func stateDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, ".local", "state", "rlock")
}

// DefaultDir is where the catalog lives unless the dashboard is given another.
func DefaultDir() string {
	return filepath.Join(stateDir(), "catalog")
}

// Providers lists the names of the registered providers, sorted.
func Providers() []string {
	providers.RLock()
	defer providers.RUnlock()
	names := make([]string, 0, len(providers.all))
	for name := range providers.all {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
