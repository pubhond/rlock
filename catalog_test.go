package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/extensions/catalog"
	"github.com/pubhond/rlock/remote"
)

// capture runs f with stdout and stderr redirected, returning the exit code
// and both streams. These tests are not parallel so that the redirection is safe.
func capture(t *testing.T, f func() int) (code int, stdout, stderr string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	ro, wo, _ := os.Pipe()
	re, we, _ := os.Pipe()
	os.Stdout, os.Stderr = wo, we
	code = f()
	wo.Close()
	we.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	ob, _ := io.ReadAll(ro)
	eb, _ := io.ReadAll(re)
	return code, string(ob), string(eb)
}

// catalogCmd runs rlock catalog the way a user does.
func catalogCmd(args []string) int { return dispatch("catalog", args) }

func catalogListCmd(args []string) int { return catalogCmd(append([]string{"list"}, args...)) }
func catalogAddCmd(args []string) int  { return catalogCmd(append([]string{"add"}, args...)) }
func catalogSyncCmd(args []string) int { return catalogCmd(append([]string{"sync"}, args...)) }

// syncEnv points rlock at a temp home with the catalog and datasets features
// on and a datasets_dir, and returns the library folder.
func syncEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	libDir := filepath.Join(home, "datasets")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, "config.json")
	if err := os.WriteFile(config, []byte(`{"features":{"catalog":true,"datasets":true},"datasets_dir":"`+libDir+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLOCK_CONFIG", config)
	return libDir
}

func TestCatalogList(t *testing.T) {
	store := catalog.Store{Dir: t.TempDir()}
	for _, e := range []catalog.Entry{
		{Name: "resnet", Kind: catalog.KindModel, Provider: "huggingface", Licence: "mit", Size: 7, Source: "org/resnet:main"},
		{Name: "data", Kind: catalog.KindDataset, Provider: "http", Licence: "cc0", Size: 3, Source: "https://a.example/data.csv"},
	} {
		if err := store.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"human", []string{"-dir", store.Dir}, []string{"NAME", "KIND", "PROVIDER", "LICENCE", "SIZE", "SOURCE", "resnet", "model", "huggingface", "mit", "data", "dataset", "http", "cc0"}},
		{"json", []string{"-dir", store.Dir, "-json"}, []string{`"name":"resnet"`, `"kind":"model"`, `"provider":"huggingface"`, `"licence":"mit"`, `"source":"org/resnet:main"`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := capture(t, func() int { return catalogListCmd(tc.args) })
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("output %q is missing %q", out, want)
				}
			}
		})
	}
}

func TestCatalogListEmpty(t *testing.T) {
	dir := t.TempDir()
	code, out, _ := capture(t, func() int { return catalogListCmd([]string{"-dir", dir}) })
	if code != 0 || !strings.Contains(out, "empty") {
		t.Errorf("exit %d, output %q, want an empty catalog", code, out)
	}
}

func TestCatalogAdd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "m.bin", time.Time{}, strings.NewReader("hello"))
	}))
	defer srv.Close()
	hfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models/org/name/revision/main" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"cardData":{"license":"mit","description":"A test model"},"siblings":[{"rfilename":"model.bin","size":20}]}`)
	}))
	defer hfSrv.Close()
	// Override the default provider with one whose API points at the test server.
	catalog.Register(catalog.HuggingFaceProvider{API: hfSrv.URL, Client: hfSrv.Client()})

	tests := []struct {
		name string
		args func(dir string) []string
		want catalog.Entry
		fail string
	}{
		{
			name: "http",
			args: func(dir string) []string {
				return []string{"-dir", dir, srv.URL + "/m.bin", "-kind", "model", "-about", "a model", "-licence", "mit"}
			},
			want: catalog.Entry{
				Name: "m.bin", Kind: catalog.KindModel, Description: "a model", Provider: "http",
				Source: srv.URL + "/m.bin", Licence: "mit",
				Files: []catalog.File{{Path: "m.bin", URL: srv.URL + "/m.bin"}},
			},
		},
		{
			name: "huggingface",
			args: func(dir string) []string { return []string{"-dir", dir, "-provider", "huggingface", "org/name"} },
			want: catalog.Entry{
				Name: "name", Kind: catalog.KindModel, Description: "A test model", Provider: "huggingface",
				Source: "models/org/name:main", Licence: "mit", Size: 20,
				Files: []catalog.File{{Path: "model.bin", URL: hfSrv.URL + "/org/name/resolve/main/model.bin", Size: 20}},
			},
		},
		{
			name: "no licence",
			args: func(dir string) []string { return []string{"-dir", dir, srv.URL + "/m.bin"} },
			fail: "licence",
		},
		{
			name: "unknown provider",
			args: func(dir string) []string { return []string{"-dir", dir, "-provider", "nope", "x"} },
			fail: "unknown provider",
		},
		{
			name: "bad kind",
			args: func(dir string) []string {
				return []string{"-dir", dir, "-provider", "http", "-kind", "banana", srv.URL + "/m.bin"}
			},
			fail: "kind must be model or dataset",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			code, _, errOut := capture(t, func() int { return catalogAddCmd(tc.args(dir)) })
			if tc.fail != "" {
				if code == 0 || !strings.Contains(errOut, tc.fail) {
					t.Errorf("exit %d, stderr %q, want a failure with %q", code, errOut, tc.fail)
				}
				return
			}
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			got, err := (catalog.Store{Dir: dir}).Get(tc.want.Name)
			if err != nil {
				t.Fatal(err)
			}
			if got.Added.IsZero() {
				t.Error("Added was not set")
			}
			got.Added = time.Time{}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("stored = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCatalogSync(t *testing.T) {
	libDir := syncEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "resnet.bin", time.Time{}, strings.NewReader("hello model"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	entry := catalog.Entry{
		Name: "resnet", Kind: catalog.KindModel, Provider: "http",
		Source: srv.URL + "/resnet.bin", Description: "a model", Licence: "mit",
		Files: []catalog.File{{Path: "resnet.bin", URL: srv.URL + "/resnet.bin"}},
	}
	if err := (catalog.Store{Dir: dir}).Put(entry); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := capture(t, func() int { return catalogSyncCmd([]string{"-dir", dir, "resnet"}) })
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "saved:") || !strings.Contains(out, "resnet.bin") {
		t.Errorf("output %q does not name the saved file", out)
	}
	data, err := os.ReadFile(filepath.Join(libDir, "resnet", "resnet.bin"))
	if err != nil || string(data) != "hello model" {
		t.Fatalf("file = %q, %v, want the downloaded content", data, err)
	}
	var ds remote.Dataset
	raw, err := os.ReadFile(filepath.Join(libDir, "resnet", "dataset.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &ds); err != nil {
		t.Fatal(err)
	}
	if ds.State != remote.DatasetReady || ds.Files != 1 {
		t.Errorf("dataset = %+v, want ready with 1 file", ds)
	}
	// A second sync skips the file that is already there.
	code, out, errOut = capture(t, func() int { return catalogSyncCmd([]string{"-dir", dir, "resnet"}) })
	if code != 0 {
		t.Fatalf("second exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "skipped:") {
		t.Errorf("second output %q does not say the file was skipped", out)
	}
}

func TestCatalogSyncWithCurl(t *testing.T) {
	libDir := syncEnv(t)
	curlDir := t.TempDir()
	script := filepath.Join(curlDir, "curl")
	content := "#!/bin/sh\ncfg=$(mktemp)\ncat > \"$cfg\"\ndest=$(sed -n 's/^output = \"\\(.*\\)\"$/\\1/p' \"$cfg\")\nprintf '%s' 'curl-payload' > \"$dest\"\nrm -f \"$cfg\"\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", curlDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RLOCK_USE_CURL", "1")
	dir := t.TempDir()
	entry := catalog.Entry{
		Name: "resnet", Kind: catalog.KindModel, Provider: "http",
		Source: "https://a.example/resnet.bin", Description: "a model", Licence: "mit",
		Files: []catalog.File{{Path: "resnet.bin", URL: "https://a.example/resnet.bin"}},
	}
	if err := (catalog.Store{Dir: dir}).Put(entry); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := capture(t, func() int { return catalogSyncCmd([]string{"-dir", dir, "resnet"}) })
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	data, err := os.ReadFile(filepath.Join(libDir, "resnet", "resnet.bin"))
	if err != nil || string(data) != "curl-payload" {
		t.Errorf("file = %q, %v, want the curl payload", data, err)
	}
}

func TestCatalogOff(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	config := filepath.Join(home, "config.json")
	if err := os.WriteFile(config, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLOCK_CONFIG", config)
	code, _, errOut := capture(t, func() int { return catalogCmd([]string{"list"}) })
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(errOut, "off") || !strings.Contains(errOut, "catalog") {
		t.Errorf("stderr %q, want the off message", errOut)
	}
}
