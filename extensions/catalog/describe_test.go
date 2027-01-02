package catalog

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/remote"
)

// withHub makes the registered provider ask a server of the test.
func withHub(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	old, _ := Get("huggingface")
	Register(HuggingFaceProvider{API: srv.URL, Client: srv.Client()})
	t.Cleanup(func() { Register(old); srv.Close() })
	return srv
}

// recorded serves answers of the real Hub.
func recorded(t *testing.T) *httptest.Server {
	return withHub(t, func(w http.ResponseWriter, r *http.Request) {
		file := map[string]string{
			"/api/models/openai-community/gpt2/tree/main":     "gpt2-tree.json",
			"/api/models/openai-community/gpt2/revision/main": "gpt2-info.json",
			"/api/datasets/stanfordnlp/imdb/revision/main":    "imdb-info.json",
		}[r.URL.Path]
		if file == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join("testdata", file))
	})
}

func TestRecordedHubAnswers(t *testing.T) {
	recorded(t)
	const sum = "248dfc3911869ec493c76e65bf2fcf7f615828b0254c12b473182f0f81d3a707"
	entry, err := Describe(t.Context(), Request{Ref: "openai-community/gpt2"})
	if err != nil {
		t.Fatal(err)
	}
	if entry.Name != "gpt2" || entry.Licence != "mit" || entry.Description == "" || entry.Source != "models/openai-community/gpt2:main" {
		t.Errorf("entry = %+v", entry)
	}
	resolved, err := Resolve(t.Context(), entry)
	if err != nil {
		t.Fatal(err)
	}
	for from, files := range map[string][]File{"describe": entry.Files, "resolve": resolved} {
		got := ""
		for _, f := range files {
			if f.Path == "model.safetensors" {
				got = f.SHA256
			}
		}
		if got != sum {
			t.Errorf("%s: checksum of the weights = %q, want %q", from, got, sum)
		}
	}
	set, err := Describe(t.Context(), Request{Ref: "https://huggingface.co/datasets/stanfordnlp/imdb"})
	if err != nil {
		t.Fatal(err)
	}
	if set.Kind != KindDataset || set.Licence != "other" || set.Provider != "huggingface" {
		t.Errorf("dataset = %+v", set)
	}
}

func TestDescribeMakesEntriesThatCanBeSynced(t *testing.T) {
	withHub(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/models/") || strings.Contains(r.URL.Path, "/bare/") {
			fmt.Fprint(w, `{"siblings":[{"rfilename":"a","size":1}]}`)
			return
		}
		fmt.Fprint(w, `{"cardData":{"license":"mit"},"siblings":[{"rfilename":"a","size":1},{"rfilename":"b","size":1}]}`)
	})
	for _, tc := range []struct {
		req        Request
		name, fail string
	}{
		{Request{Ref: "Qwen/Qwen2.5-0.5B-Instruct"}, "qwen2.5-0.5b-instruct", ""},
		{Request{Ref: "sentence-transformers/all-MiniLM-L6-v2"}, "all-minilm-l6-v2", ""},
		{Request{Ref: "org/name", Name: "mine"}, "mine", ""},
		{Request{Ref: "org/name", Name: "Not Good"}, "", "cannot be the name"},
		{Request{Ref: "org/bare/x"}, "", "org/name"},
		{Request{Ref: "bare/xy"}, "", "licence"},
		{Request{Ref: "bare/x", Licence: "cc0"}, "", "cannot be the name"},
		{Request{Ref: "bare/x", Licence: "cc0", Name: "x1"}, "x1", ""},
		{Request{Ref: "https://huggingface.co/datasets/org/name", Kind: KindModel}, "", "not a model"},
		{Request{Ref: "org/name", SHA256: strings.Repeat("a", 64)}, "", "single file"},
		{Request{Ref: "https://a.example/My File.zip", Licence: "cc0", SHA256: "nonsense"}, "", "64 hexadecimal"},
		{Request{Ref: "https://a.example/My File.zip", Licence: "cc0", SHA256: strings.Repeat("A", 64)}, "my-file.zip", ""},
		{Request{Ref: "https://huggingface.co/org/name/resolve/main/one.bin", Licence: "cc0"}, "one.bin", ""},
	} {
		got, err := Describe(t.Context(), tc.req)
		if tc.fail != "" {
			if err == nil || !strings.Contains(err.Error(), tc.fail) {
				t.Errorf("%+v: %v, want %q", tc.req, err, tc.fail)
			}
			continue
		}
		if err != nil || got.Name != tc.name {
			t.Errorf("%+v = %q, %v, want %q", tc.req, got.Name, err, tc.name)
			continue
		}
		if !remote.ValidDataset(got.Name) || got.Description == "" || got.Licence == "" {
			t.Errorf("%+v cannot be synced: %+v", tc.req, got)
		}
	}
}

// A model and a dataset may share their name.
func TestTheKindSurvivesUntilTheSync(t *testing.T) {
	withHub(t, func(w http.ResponseWriter, r *http.Request) {
		kind := strings.Split(r.URL.Path, "/")[2]
		if strings.Contains(r.URL.Path, "/tree/") {
			fmt.Fprintf(w, `[{"type":"file","path":"%s.bin","size":1}]`, kind)
			return
		}
		fmt.Fprintf(w, `{"cardData":{"license":"mit"},"siblings":[{"rfilename":"%s.bin","size":1}]}`, kind)
	})
	for _, tc := range []struct {
		req  Request
		want string
	}{
		{Request{Ref: "https://huggingface.co/datasets/org/name"}, "datasets.bin"},
		{Request{Ref: "org/name", Kind: KindDataset}, "datasets.bin"},
		{Request{Ref: "org/name"}, "models.bin"},
	} {
		entry, err := Describe(t.Context(), tc.req)
		if err != nil {
			t.Fatal(err)
		}
		files, err := Resolve(t.Context(), entry)
		if err != nil || len(files) != 1 || files[0].Path != tc.want {
			t.Errorf("%+v resolved to %+v, %v, want %s", tc.req, files, err, tc.want)
		}
	}
}

func TestResolveKeepsWhatTheEntryKnows(t *testing.T) {
	sum := strings.Repeat("a", 64)
	entry := Entry{Name: "m", Provider: "http", Source: "https://a.example/m.bin", Files: []File{{Path: "m.bin", URL: "https://a.example/m.bin", SHA256: sum, Size: 7}}}
	files, err := Resolve(t.Context(), entry)
	if err != nil || len(files) != 1 || files[0].SHA256 != sum || files[0].Size != 7 {
		t.Errorf("Resolve = %+v, %v, want the stored checksum and size", files, err)
	}
	withHub(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"type":"file","path":"m.bin","size":7,"lfs":{"oid":"%s"}}]`, strings.Repeat("b", 64))
	})
	entry.Provider, entry.Source, entry.Kind = "huggingface", "org/name:main", KindModel
	if _, err := Resolve(t.Context(), entry); err == nil || !strings.Contains(err.Error(), "changed at its source") {
		t.Errorf("err = %v, want the changed file reported", err)
	}
}

func TestItemsRefusesNamesOfTheLibrary(t *testing.T) {
	for _, name := range []string{"dataset.json", ".rlock-catalog.json", ".rlock-unpacked.json", "a\noutput = \"/tmp/x\""} {
		if _, err := Items([]File{{Path: name, URL: "https://a.example/f"}}); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
	if _, err := Items([]File{{Path: "sub/dataset.json", URL: "https://a.example/f"}}); err != nil {
		t.Error(err)
	}
}

func TestStoreAddKeepsTheOther(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "new")}
	alice := Entry{Name: "bert", Provider: "huggingface", Kind: KindModel, Source: "models/alice/bert:main"}
	if err := s.Add(alice); err != nil {
		t.Fatal(err)
	}
	mallory := alice
	mallory.Source = "models/mallory/bert:main"
	if err := s.Add(mallory); !errors.Is(err, ErrTaken) {
		t.Errorf("err = %v, want ErrTaken", err)
	}
	alice.Description = "updated"
	if err := s.Add(alice); err != nil {
		t.Error("adding the same again:", err)
	}
	if got, err := s.Get("bert"); err != nil || got.Source != alice.Source || got.Description != "updated" {
		t.Errorf("entry = %+v, %v", got, err)
	}
	if info, err := os.Stat(s.file("bert")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", info, err)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Dir, "*.new")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestLibraryName(t *testing.T) {
	for from, want := range map[string]string{"Llama-3.1_8B": "llama-3.1_8b", "My Set!": "my-set", "..x": "x"} {
		if got := libraryName(from); got != want {
			t.Errorf("libraryName(%q) = %q, want %q", from, got, want)
		}
	}
}
