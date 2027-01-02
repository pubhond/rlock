package catalog

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestHuggingFaceProviderIsRegistered(t *testing.T) {
	t.Parallel()
	p, ok := Get("huggingface")
	if !ok || p.Name() != "huggingface" {
		t.Fatalf("the huggingface provider is not registered: %v, %v", p, ok)
	}
}

func TestParseHFRef(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ref      string
		repo     string
		rev      string
		kind     Kind
		failPart string
	}{
		{"short", "org/name", "org/name", "main", "", ""},
		{"revision", "org/name:v1.0", "org/name", "v1.0", "", ""},
		{"model", "models/org/name:v1", "org/name", "v1", KindModel, ""},
		{"dataset", "datasets/org/name", "org/name", "main", KindDataset, ""},
		{"an owner called datasets", "datasets/name", "datasets/name", "main", "", ""},
		{"revision slash", "org/name:refs/convert/parquet", "org/name", "refs/convert/parquet", "", ""},
		{"url", "https://huggingface.co/org/name", "org/name", "main", KindModel, ""},
		{"url tree", "https://huggingface.co/org/name/tree/abc123", "org/name", "abc123", KindModel, ""},
		{"url dataset", "https://huggingface.co/datasets/org/name", "org/name", "main", KindDataset, ""},
		{"url dataset tree", "https://huggingface.co/datasets/org/name/tree/v1", "org/name", "v1", KindDataset, ""},
		{"url any host", "http://127.0.0.1:9/org/name/tree/x", "", "", "", "huggingface.co"},
		{"empty", "", "", "", "", "empty"},
		{"no slash", "org", "", "", "", "org/name"},
		{"trailing slash", "org/", "", "", "", "org/name"},
		{"leading slash", "/name", "", "", "", "org/name"},
		{"too many slashes", "org/name/extra", "", "", "", "org/name"},
		{"url bare", "https://huggingface.co/", "", "", "", "repo URL"},
		{"url one part", "https://huggingface.co/org", "", "", "", "repo URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, rev, kind, err := parseHFRef(tc.ref)
			if tc.failPart != "" {
				if err == nil || !strings.Contains(err.Error(), tc.failPart) {
					t.Errorf("parseHFRef(%q) = %q, %q, %q, %v, want error containing %q", tc.ref, repo, rev, kind, err, tc.failPart)
				}
				return
			}
			if err != nil || repo != tc.repo || rev != tc.rev || kind != tc.kind {
				t.Errorf("parseHFRef(%q) = %q, %q, %q, %v, want %q, %q, %q", tc.ref, repo, rev, kind, err, tc.repo, tc.rev, tc.kind)
			}
		})
	}
}

func TestHuggingFaceResolve(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/models/org/name/tree/") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `[
			{"type":"directory","path":"sub","size":0},
			{"type":"file","path":"config.json","size":10},
			{"type":"file","path":"sub/model.bin","size":20}
		]`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	files, err := p.Resolve(t.Context(), "org/name")
	if err != nil {
		t.Fatal(err)
	}
	want := []File{
		{Path: "config.json", URL: srv.URL + "/org/name/resolve/main/config.json", Size: 10},
		{Path: "sub/model.bin", URL: srv.URL + "/org/name/resolve/main/sub/model.bin", Size: 20},
	}
	if !reflect.DeepEqual(files, want) {
		t.Errorf("Resolve = %+v, want %+v", files, want)
	}
}

func TestHuggingFaceResolveDatasetURL(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/datasets/org/name/tree/") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `[{"type":"file","path":"data.csv","size":7}]`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	files, err := p.Resolve(t.Context(), "https://huggingface.co/datasets/org/name")
	if err != nil {
		t.Fatal(err)
	}
	want := []File{
		{Path: "data.csv", URL: srv.URL + "/datasets/org/name/resolve/main/data.csv", Size: 7},
	}
	if !reflect.DeepEqual(files, want) {
		t.Errorf("Resolve = %+v, want %+v", files, want)
	}
}

func TestHuggingFaceResolveFallsBackToDatasets(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/models/"):
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/api/datasets/org/name/tree/"):
			fmt.Fprint(w, `[{"type":"file","path":"data.csv","size":7}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	files, err := p.Resolve(t.Context(), "org/name")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Path != "data.csv" || files[0].Size != 7 {
		t.Errorf("Resolve = %+v, want the dataset file", files)
	}
	if files[0].URL != srv.URL+"/datasets/org/name/resolve/main/data.csv" {
		t.Errorf("Resolve URL = %q, want a /datasets/ URL", files[0].URL)
	}
}

func TestHuggingFaceResolveFallsBackOn401(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/models/"):
			http.Error(w, "gated", http.StatusUnauthorized)
		case strings.HasPrefix(r.URL.Path, "/api/datasets/org/name/tree/"):
			fmt.Fprint(w, `[{"type":"file","path":"data.csv","size":7}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client(), Token: "tok"}
	files, err := p.Resolve(t.Context(), "org/name")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Path != "data.csv" {
		t.Errorf("Resolve = %+v, want the dataset file after a 401", files)
	}
}

func TestHuggingFaceGatedBothError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gated", http.StatusUnauthorized)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client(), Token: "tok"}
	_, err := p.Resolve(t.Context(), "org/name")
	if err == nil || !strings.Contains(err.Error(), "not found, or it needs a token") {
		t.Errorf("Resolve error = %v, want \"not found, or it needs a token\"", err)
	}
}

func TestHuggingFaceResolveRetriesWithToken(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var headers []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "gated", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `[{"type":"file","path":"a.bin","size":3}]`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client(), Token: "tok"}
	if _, err := p.Resolve(t.Context(), "org/name"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), headers...)
	mu.Unlock()
	if !reflect.DeepEqual(got, []string{"", "Bearer tok"}) {
		t.Errorf("authorization headers = %v, want [\"\", \"Bearer tok\"]", got)
	}
}

func TestHuggingFaceResolveUsesStoredToken(t *testing.T) {
	// Not parallel: it changes the environment and the token file.
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	if err := SetToken("huggingface", "stored-tok"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var headers []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "gated", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `[{"type":"file","path":"a.bin","size":3}]`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	if _, err := p.Resolve(t.Context(), "org/name"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), headers...)
	mu.Unlock()
	if !reflect.DeepEqual(got, []string{"", "Bearer stored-tok"}) {
		t.Errorf("authorization headers = %v, want [\"\", \"Bearer stored-tok\"]", got)
	}
}

func TestHuggingFaceCorruptTokenDoesNotBlockPublicRepo(t *testing.T) {
	// Not parallel: it changes the environment.
	dir := t.TempDir()
	t.Setenv("RLOCK_CONFIG_DIR", dir)
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	if err := os.WriteFile(filepath.Join(dir, "tokens.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"type":"file","path":"a.bin","size":3}]`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	if _, err := p.Resolve(t.Context(), "org/name"); err != nil {
		t.Fatalf("Resolve = %v, want success for a public repo despite a corrupt tokens file", err)
	}
}

func TestHuggingFaceCorruptTokenBlocksGatedRepo(t *testing.T) {
	// Not parallel: it changes the environment.
	dir := t.TempDir()
	t.Setenv("RLOCK_CONFIG_DIR", dir)
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	if err := os.WriteFile(filepath.Join(dir, "tokens.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gated", http.StatusUnauthorized)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	if _, err := p.Resolve(t.Context(), "org/name"); err == nil {
		t.Fatal("Resolve did not propagate the token error for a gated repo")
	}
}

func TestHuggingFaceResolveNoTokenNoRetry(t *testing.T) {
	// Not parallel: it changes the environment.
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	var mu sync.Mutex
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Error(w, "gated", http.StatusUnauthorized)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	if _, err := p.Resolve(t.Context(), "org/name"); err == nil || !strings.Contains(err.Error(), "needs a token") {
		t.Fatalf("Resolve error = %v, want \"needs a token\"", err)
	}
	mu.Lock()
	got := append([]string(nil), auths...)
	mu.Unlock()
	// models then datasets, neither carrying a bearer token.
	if len(got) != 2 || got[0] != "" || got[1] != "" {
		t.Errorf("authorization headers = %v, want two empty headers (no token retry)", got)
	}
}

func TestHuggingFaceResolveFollowsPagination(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		if r.URL.Path != "/api/models/org/name/tree/main" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("cursor") == "" {
			w.Header().Set("Link", `<`+base+`/api/models/org/name/tree/main?cursor=2>; rel="next"`)
			fmt.Fprint(w, `[{"type":"file","path":"a.bin","size":1}]`)
			return
		}
		fmt.Fprint(w, `[{"type":"file","path":"b.bin","size":2}]`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	files, err := p.Resolve(t.Context(), "org/name")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Path != "a.bin" || files[1].Path != "b.bin" {
		t.Errorf("Resolve = %+v, want a.bin and b.bin", files)
	}
}

func TestHuggingFacePaginationSkipsTokenCrossOrigin(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var auths []string
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		fmt.Fprint(w, `[{"type":"file","path":"b.bin","size":2}]`)
	}))
	defer next.Close()

	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "gated", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Link", `<`+next.URL+`/api/models/org/name/tree/main?cursor=2>; rel="next"`)
		fmt.Fprint(w, `[{"type":"file","path":"a.bin","size":1}]`)
	}))
	defer main.Close()

	p := HuggingFaceProvider{API: main.URL, Client: main.Client(), Token: "tok"}
	if _, err := p.Resolve(t.Context(), "org/name"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), auths...)
	mu.Unlock()
	want := []string{"", "Bearer tok", ""}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("authorization headers = %v, want %v (no token on the other origin)", got, want)
	}
}

func TestHuggingFaceResolveFillsSHA256(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"type":"file","path":"m.bin","size":5,"lfs":{"oid":"abc123","size":5}}]`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	files, err := p.Resolve(t.Context(), "org/name")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].SHA256 != "abc123" || files[0].Size != 5 {
		t.Errorf("Resolve = %+v, want sha256 abc123 size 5", files)
	}
}

func TestHuggingFaceDescribe(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models/org/name/revision/main" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{
			"id":"org/name",
			"tags":["pytorch","text"],
			"cardData":{"license":"mit","description":"A test model"},
			"siblings":[
				{"rfilename":"config.json","size":10},
				{"rfilename":"model.bin","size":20}
			]
		}`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	entry, err := p.Describe(t.Context(), "org/name")
	if err != nil {
		t.Fatal(err)
	}
	want := &Entry{
		Name:        "name",
		Kind:        KindModel,
		Description: "A test model",
		Provider:    "huggingface",
		Source:      "models/org/name:main",
		Licence:     "mit",
		Size:        30,
		Tags:        []string{"pytorch", "text"},
		Files: []File{
			{Path: "config.json", URL: srv.URL + "/org/name/resolve/main/config.json", Size: 10},
			{Path: "model.bin", URL: srv.URL + "/org/name/resolve/main/model.bin", Size: 20},
		},
	}
	if !reflect.DeepEqual(entry, want) {
		t.Errorf("Describe = %+v, want %+v", entry, want)
	}
}

func TestHuggingFaceDescribeUsesRevision(t *testing.T) {
	t.Parallel()
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.EscapedPath()
		fmt.Fprint(w, `{"cardData":{"license":"mit"},"siblings":[]}`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	entry, err := p.Describe(t.Context(), "org/name:refs/convert/parquet")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Source != "models/org/name:refs/convert/parquet" {
		t.Errorf("Source = %q, want the revision kept", entry.Source)
	}
	if got != "/api/models/org/name/revision/refs%2Fconvert%2Fparquet" {
		t.Errorf("info path = %q, want the escaped revision", got)
	}
}

func TestHuggingFaceDescribeFallsBackToDatasets(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/datasets/org/name/revision/main":
			fmt.Fprint(w, `{"cardData":{"license":"cc0"},"siblings":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	entry, err := p.Describe(t.Context(), "org/name")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Kind != KindDataset || entry.Name != "name" || entry.Source != "datasets/org/name:main" || entry.Licence != "cc0" {
		t.Errorf("Describe = %+v, want a dataset entry", entry)
	}
}

func TestHuggingFaceMissingEverywhere(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	if _, err := p.Resolve(t.Context(), "org/name"); err == nil {
		t.Error("Resolve did not report a missing repo")
	}
	if entry, err := p.Describe(t.Context(), "org/name"); err == nil || entry != nil {
		t.Errorf("Describe = %+v, %v, want an error and no entry", entry, err)
	}
}

func TestHuggingFaceDescribeLooseCardData(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"cardData":{"license":["mit"],"description":123},"siblings":null}`)
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	entry, err := p.Describe(t.Context(), "org/name")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Licence != "mit" || entry.Description != "" || entry.Size != 0 || len(entry.Files) != 0 {
		t.Errorf("Describe = %+v, want the licence of the list, no description and no files", entry)
	}
}

func TestHuggingFaceClientTimeout(t *testing.T) {
	t.Parallel()
	if got := (HuggingFaceProvider{}).client().Timeout; got == 0 {
		t.Errorf("the default client has no timeout")
	}
}

func TestResolveURLSlashRevision(t *testing.T) {
	t.Parallel()
	got := resolveURL("https://huggingface.co", "org/name", KindModel, "refs/convert/parquet", "config.json")
	want := "https://huggingface.co/org/name/resolve/refs%2Fconvert%2Fparquet/config.json"
	if got != want {
		t.Errorf("resolveURL = %q, want %q", got, want)
	}
}

func TestHuggingFaceExplicitDatasetURLDoesNotFallBackToModel(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/models/org/name/tree/"):
			fmt.Fprint(w, `[{"type":"file","path":"model.bin","size":20}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	if _, err := p.Resolve(t.Context(), "https://huggingface.co/datasets/org/name"); err == nil {
		t.Fatal("Resolve fell back to a model's files for an explicit dataset URL")
	}
}

func TestHuggingFaceExplicitDatasetURLDescribeDoesNotFallBack(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/models/org/name/revision/"):
			fmt.Fprint(w, `{"cardData":{"license":"mit"},"siblings":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client()}
	if entry, err := p.Describe(t.Context(), "https://huggingface.co/datasets/org/name"); err == nil || entry != nil {
		t.Errorf("Describe = %+v, %v, want an error and no entry for an explicit dataset URL", entry, err)
	}
}

func TestHuggingFaceGatedThenNotFoundKeepsTokenMessage(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/models/"):
			http.Error(w, "gated", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := HuggingFaceProvider{API: srv.URL, Client: srv.Client(), Token: "tok"}
	if _, err := p.Resolve(t.Context(), "org/name"); err == nil || !strings.Contains(err.Error(), "needs a token") {
		t.Errorf("Resolve error = %v, want \"needs a token\"", err)
	}
	if _, err := p.Describe(t.Context(), "org/name"); err == nil || !strings.Contains(err.Error(), "needs a token") {
		t.Errorf("Describe error = %v, want \"needs a token\"", err)
	}
}
