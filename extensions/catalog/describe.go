package catalog

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/pubhond/rlock/download"
	"github.com/pubhond/rlock/remote"
)

// Request is something to add to the catalog. Only Ref is always needed.
type Request struct {
	Ref      string `json:"ref"`
	Provider string `json:"provider"`
	Kind     Kind   `json:"kind"`
	Name     string `json:"name"`
	About    string `json:"about"`
	Licence  string `json:"licence"`
	SHA256   string `json:"sha256"`

	// Known, when set, says what is known already about an entry with this
	// name, for when neither the request nor the source says it.
	Known func(name string) (about, licence string) `json:"-"`
}

// Describe makes the entry for a request. What it returns can be synced: it has
// a name, a description and a licence that the dataset library accepts.
func Describe(ctx context.Context, req Request) (Entry, error) {
	var none Entry
	if req.Kind != "" && req.Kind != KindModel && req.Kind != KindDataset {
		return none, fmt.Errorf("the kind must be model or dataset, not %q", req.Kind)
	}
	req.Ref = strings.TrimSpace(req.Ref)
	name := cmp.Or(req.Provider, providerFor(req.Ref))
	p, err := provider(name)
	if err != nil {
		return none, err
	}
	if name == "huggingface" {
		if req.Ref, err = hfRefOfKind(req.Ref, req.Kind); err != nil {
			return none, err
		}
	}
	found, err := p.Describe(ctx, req.Ref)
	if err != nil {
		return none, err
	}
	if found == nil {
		return none, fmt.Errorf("%s could not describe %q", name, req.Ref)
	}
	e := *found
	e.Provider, e.Kind = p.Name(), cmp.Or(req.Kind, e.Kind)
	e.Name = cmp.Or(strings.TrimSpace(req.Name), libraryName(e.Name))
	if !remote.ValidDataset(e.Name) {
		return none, fmt.Errorf("%q cannot be the name of an entry: give one with 2 to 64 small letters, digits, dots, dashes and underscores", e.Name)
	}
	var about, licence string
	if req.Known != nil {
		about, licence = req.Known(e.Name)
	}
	e.Description = cmp.Or(strings.TrimSpace(req.About), strings.TrimSpace(e.Description), about, strings.TrimSpace(string(e.Kind)+" "+e.Source))
	e.Licence = cmp.Or(strings.TrimSpace(req.Licence), strings.TrimSpace(e.Licence), licence)
	if e.Licence == "" {
		return none, fmt.Errorf("%s does not say its licence, and the library needs one: find it and give it too", e.Name)
	}
	if req.SHA256 != "" {
		if len(e.Files) != 1 {
			return none, fmt.Errorf("a checksum goes with a single file, and %s has %d", e.Name, len(e.Files))
		}
		e.Files = slices.Clone(e.Files)
		e.Files[0].SHA256 = strings.ToLower(req.SHA256)
	}
	if len(e.Files) == 0 {
		return e, nil
	}
	_, err = Items(e.Files)
	return e, err
}

// Resolve lists the files of an entry as they are now at its source. What only
// the entry says about them, such as a checksum, is kept.
func Resolve(ctx context.Context, e Entry) ([]File, error) {
	p, err := provider(e.Provider)
	if err != nil {
		return nil, err
	}
	files, err := p.Resolve(ctx, e.ref())
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		files = e.Files
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s has no files to sync", e.Name)
	}
	files = slices.Clone(files)
	for i := range files {
		f := &files[i]
		at := slices.IndexFunc(e.Files, func(old File) bool { return old.Path == f.Path })
		if at < 0 {
			continue
		}
		old := e.Files[at]
		if f.SHA256 != "" && old.SHA256 != "" && !strings.EqualFold(f.SHA256, old.SHA256) {
			return nil, fmt.Errorf("%s changed at its source since %s was added. To take the new version, add it to the catalog again", f.Path, e.Name)
		}
		if f.SHA256 == "" && old.SHA256 != "" {
			f.SHA256, f.Size = old.SHA256, old.Size
		}
		f.Size = cmp.Or(f.Size, old.Size)
	}
	_, err = Items(files)
	return files, err
}

// Items makes downloads of files, and refuses names that the library uses.
func Items(files []File) ([]download.Item, error) {
	items := make([]download.Item, len(files))
	for i, f := range files {
		first, _, _ := strings.Cut(f.Path, "/")
		if strings.EqualFold(path.Clean(f.Path), "dataset.json") || strings.HasPrefix(strings.ToLower(first), ".rlock-") {
			return nil, fmt.Errorf("it has a file %q, a name that the dataset library uses itself", f.Path)
		}
		items[i] = download.Item{URL: f.URL, Name: f.Path, SHA256: strings.ToLower(f.SHA256), Size: f.Size}
	}
	return items, download.Check(items)
}

// Origin says where an entry is from. Two entries with the same origin are the
// same thing, whatever they are called.
func (e Entry) Origin() string { return e.Provider + " " + e.ref() }

// From reports whether a dataset with these sources was filled from this entry.
func (e Entry) From(sources []string) bool {
	return e.Source != "" && (slices.Contains(sources, e.Source) || slices.Contains(sources, e.ref()))
}

// ref is the source for the provider. An older entry may lack its kind there.
func (e Entry) ref() string {
	if e.Provider == "huggingface" {
		if ref, err := hfRefOfKind(e.Source, e.Kind); err == nil {
			return ref
		}
	}
	return e.Source
}

func provider(name string) (Provider, error) {
	p, ok := Get(name)
	if !ok {
		return nil, fmt.Errorf("unknown provider %q; providers: %s", name, strings.Join(Providers(), ", "))
	}
	return p, nil
}

// providerFor picks the provider of a reference that comes without one.
func providerFor(ref string) string {
	if (strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://")) && !isHFRepoURL(ref) {
		return "http"
	}
	return "huggingface"
}

var notInName = regexp.MustCompile(`[^a-z0-9._-]+`)

// libraryName makes a name that the dataset library accepts from that of a repo or file.
func libraryName(name string) string {
	name = strings.Trim(notInName.ReplaceAllString(strings.ToLower(name), "-"), "-._")
	return name[:min(len(name), 64)]
}
