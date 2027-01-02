package catalog

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"
)

// fake is a Provider for registry tests.
type fake struct {
	name  string
	files []File
	entry *Entry
}

func (f fake) Name() string                                     { return f.name }
func (f fake) Resolve(context.Context, string) ([]File, error)  { return f.files, nil }
func (f fake) Describe(context.Context, string) (*Entry, error) { return f.entry, nil }

func TestRegistryRoundTrip(t *testing.T) {
	t.Parallel()
	p := fake{name: "registry-test", files: []File{{Path: "a.bin", URL: "https://a.example/a.bin"}}}
	Register(p)
	got, ok := Get("registry-test")
	if !ok || got.Name() != "registry-test" {
		t.Fatalf("Get = %v, %v, want the registered provider", got, ok)
	}
	files, err := got.Resolve(t.Context(), "https://a.example/a.bin")
	if err != nil || len(files) != 1 || files[0].Path != "a.bin" {
		t.Errorf("Resolve = %v, %v", files, err)
	}
}

func TestGetUnknownProvider(t *testing.T) {
	t.Parallel()
	if p, ok := Get("no-such-provider-xyz"); ok || p != nil {
		t.Errorf("an unknown provider was found: %v, %v", p, ok)
	}
}

func TestRegisterIgnoresNil(t *testing.T) {
	t.Parallel()
	Register(nil)
	if _, ok := Get(""); ok {
		t.Error("a nil provider was registered under an empty name")
	}
}

func TestHTTPProviderIsRegistered(t *testing.T) {
	t.Parallel()
	p, ok := Get("http")
	if !ok || p.Name() != "http" {
		t.Fatalf("the http provider is not registered: %v, %v", p, ok)
	}
}

func TestProvidersSorted(t *testing.T) {
	t.Parallel()
	names := Providers()
	if !sort.StringsAreSorted(names) {
		t.Errorf("Providers() = %v, want sorted", names)
	}
	for _, want := range []string{"http", "huggingface"} {
		found := false
		for _, name := range names {
			if name == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Providers() = %v, missing %q", names, want)
		}
	}
}

func TestEntryJSONTags(t *testing.T) {
	t.Parallel()
	full := Entry{
		Name: "resnet", Kind: KindModel, Description: "a model", Provider: "http",
		Source: "https://a.example/resnet.bin", Licence: "mit", Size: 7,
		Files: []File{{Path: "resnet.bin", URL: "https://a.example/resnet.bin", SHA256: "a", Size: 7}},
		Tags:  []string{"vision"}, AddedBy: "who", Added: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	data, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{`"name":"resnet"`, `"kind":"model"`, `"provider":"http"`, `"source":`, `"licence":"mit"`, `"size":7`, `"added_by":"who"`, `"added":"2024-01-02T03:04:05Z"`, `"sha256":"a"`} {
		if !strings.Contains(text, want) {
			t.Errorf("json %s is missing %s", text, want)
		}
	}
	// Optional fields stay out when empty.
	empty, err := json.Marshal(Entry{Name: "x", Kind: KindDataset})
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{`"description"`, `"provider"`, `"source"`, `"licence"`, `"size"`, `"files"`, `"tags"`, `"added_by"`} {
		if strings.Contains(string(empty), gone) {
			t.Errorf("an empty optional field was written: %s", gone)
		}
	}
}
