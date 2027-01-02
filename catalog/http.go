package catalog

import (
	"context"
	"fmt"
	"net/url"
	"path"

	"github.com/pubhond/rlock/download"
)

// HTTPProvider describes a single URL.
type HTTPProvider struct{}

func init() { Register(HTTPProvider{}) }

// Name is the provider name in the registry.
func (HTTPProvider) Name() string { return "http" }

// Resolve treats ref as one URL and returns it as the single file.
func (HTTPProvider) Resolve(_ context.Context, ref string) ([]File, error) {
	name, err := fileName(ref)
	if err != nil {
		return nil, err
	}
	return []File{{Path: name, URL: ref}}, nil
}

// Describe returns a minimal entry for ref. An address with a query is refused:
// the query may hold a key, so the catalog must not keep it, and without it the
// server may well send another file.
func (h HTTPProvider) Describe(_ context.Context, ref string) (*Entry, error) {
	name, err := fileName(ref)
	if err != nil {
		return nil, err
	}
	address := download.Item{URL: ref}.Address()
	if u, err := url.Parse(ref); err != nil || u.RawQuery != "" {
		return nil, fmt.Errorf("%s has a part behind a ?, which the catalog does not keep because it may hold a key. Leave it out if the file is the same without it, or else use: rlock download -dataset", address)
	}
	return &Entry{Name: name, Provider: h.Name(), Source: address, Files: []File{{Path: name, URL: address}}}, nil
}

// fileName is the name to save ref under: the basename of its path.
func fileName(ref string) (string, error) {
	u, err := url.Parse(ref)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("%q is not an http or https address", download.Item{URL: ref}.Address())
	}
	if u.User != nil {
		return "", fmt.Errorf("an address with credentials must not be used: %s", download.Item{URL: ref}.Address())
	}
	name := path.Base(u.Path)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "", fmt.Errorf("%q has no usable file name", download.Item{URL: ref}.Address())
	}
	return name, nil
}
