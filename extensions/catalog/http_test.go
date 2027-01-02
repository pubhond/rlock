package catalog

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/download"
)

func TestHTTPProviderResolve(t *testing.T) {
	t.Parallel()
	p := HTTPProvider{}
	for _, tc := range []struct {
		name string
		ref  string
		want string
		fail string
	}{
		{"basename with a query", "https://a.example/models/m.bin?key=x", "m.bin", ""},
		{"plain", "http://a.example/x", "x", ""},
		{"no name", "https://a.example/", "", "no usable file name"},
		{"not http", "ftp://a.example/x", "", "not an http or https"},
		{"dots", "https://a.example/..", "", "no usable file name"},
		{"userinfo", "https://user:pass@a.example/x", "", "credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files, err := p.Resolve(t.Context(), tc.ref)
			if tc.fail != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fail) {
					t.Errorf("Resolve(%q) = %v, %v, want %q", tc.ref, files, err, tc.fail)
				}
				return
			}
			if err != nil || len(files) != 1 || files[0].Path != tc.want || files[0].URL != tc.ref {
				t.Errorf("Resolve(%q) = %v, %v", tc.ref, files, err)
			}
		})
	}
}

func TestHTTPProviderDescribe(t *testing.T) {
	t.Parallel()
	p := HTTPProvider{}
	entry, err := p.Describe(t.Context(), "https://a.example/models/m.bin")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Name != "m.bin" || entry.Provider != "http" || entry.Source != "https://a.example/models/m.bin" {
		t.Errorf("Describe = %+v", entry)
	}
	if len(entry.Files) != 1 || entry.Files[0].Path != "m.bin" || entry.Files[0].URL != "https://a.example/models/m.bin" {
		t.Errorf("Files = %+v", entry.Files)
	}
}

func TestHTTPProviderDescribeRefusesSecrets(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"https://a.example/models/m.bin?X-Amz-Signature=deadbeef", "https://a.example/download?id=deadbeef", "https://user:deadbeef@a.example/models/m.bin"} {
		entry, err := HTTPProvider{}.Describe(t.Context(), ref)
		if err == nil {
			t.Errorf("Describe(%s) = %+v, want it refused: the entry would stand for another file", ref, entry)
		} else if strings.Contains(err.Error(), "deadbeef") {
			t.Errorf("the error shows the secret: %v", err)
		}
	}
}

func serveCatalog(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "m.bin", time.Time{}, bytes.NewReader(body))
	}
}

// fetchOne downloads one file and returns how it ended.
func fetchOne(t *testing.T, it download.Item, dir string) download.Result {
	t.Helper()
	var got []download.Result
	f := download.New(dir, 0, 1)
	f.Patience = 1
	if err := Fetch(t.Context(), f, []download.Item{it}, func(r download.Result) { got = append(got, r) }); err != nil {
		return download.Result{Error: err.Error()}
	}
	if len(got) != 1 {
		t.Fatalf("results = %+v, want one", got)
	}
	return got[0]
}

func TestFetch(t *testing.T) {
	t.Parallel()
	body := []byte("hello model")
	srv := httptest.NewServer(serveCatalog(body))
	defer srv.Close()
	dir := t.TempDir()
	got := fetchOne(t, download.Item{URL: srv.URL + "/m.bin"}, dir)
	if got.Error != "" || got.Name != "m.bin" || got.Size != int64(len(body)) {
		t.Fatalf("Fetch = %+v", got)
	}
	data, err := os.ReadFile(filepath.Join(dir, "m.bin"))
	if err != nil || string(data) != string(body) {
		t.Errorf("file = %q, %v", data, err)
	}
}

// writeStubCurl puts a fake curl in PATH that reads the URL and output from a
// curl --config file on stdin, records the url, then writes body.
func writeStubCurl(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "curl")
	content := fmt.Sprintf(`#!/bin/sh
cfg=$(mktemp)
cat > "$cfg"
dest=$(sed -n 's/^output = "\(.*\)"$/\1/p' "$cfg")
url=$(sed -n 's/^url = "\(.*\)"$/\1/p' "$cfg")
printf '%%s' '%s' > "$dest"
printf '%%s\n' "$url" > "$(dirname "$dest")/curl-url.txt"
cp "$cfg" "$(dirname "$dest")/curl-config.txt"
printf '%%s\n' "$@" > "$(dirname "$dest")/curl-args.txt"
rm -f "$cfg"
`, body)
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func withStubCurl(t *testing.T, body string) {
	t.Helper()
	t.Setenv("PATH", writeStubCurl(t, body)+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestFetchDoesNotUseCurlAfterA404(t *testing.T) {
	// Not parallel: it changes PATH and the environment.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	withStubCurl(t, "should-not-run")
	dir := t.TempDir()
	if got := fetchOne(t, download.Item{URL: srv.URL + "/gone.bin"}, dir); !strings.Contains(got.Error, "404") {
		t.Fatalf("Fetch = %+v, want the 404", got)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "curl-url.txt")); statErr == nil {
		t.Error("curl ran after a definitive 404")
	}
}

func TestTransportError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		msg  string
		want bool
	}{
		{"dial tcp: connection refused", true},
		{"lookup a.example: no such host", true},
		{"context deadline exceeded", true},
		{"gave up after 40 attempts without progress: dial tcp", true},
		{"the server answered 404 Not Found", false},
		{"the server answered 401 Unauthorized", false},
		{"not enough disk space: 1 GB to go", false},
		{"the checksum was wrong twice", false},
		{"a file with this name exists", false},
		{"this address does not work", false},
		{"got 5 bytes, expected 7", false},
	} {
		if got := transportError(fmt.Errorf("%s", tc.msg)); got != tc.want {
			t.Errorf("transportError(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
	if transportError(nil) {
		t.Error("transportError(nil) = true, want false")
	}
}

func TestFetchForcesCurl(t *testing.T) {
	// Not parallel: it changes PATH and the environment.
	withStubCurl(t, "curl-wins")
	t.Setenv("RLOCK_USE_CURL", "1")
	dir := t.TempDir()
	if got := fetchOne(t, download.Item{URL: "https://a.example/m.bin"}, dir); got.Error != "" || got.Name != "m.bin" {
		t.Fatalf("Fetch = %+v", got)
	}
	data, err := os.ReadFile(filepath.Join(dir, "m.bin"))
	if err != nil || string(data) != "curl-wins" {
		t.Errorf("file = %q, %v", data, err)
	}
	url, err := os.ReadFile(filepath.Join(dir, "curl-url.txt"))
	if err != nil || string(url) != "https://a.example/m.bin\n" {
		t.Errorf("curl was asked for %q, %v", url, err)
	}
}

func TestCurl(t *testing.T) {
	// Not parallel: it changes PATH.
	withStubCurl(t, "payload")
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.bin")
	if _, _, err := curl(t.Context(), "https://a.example/out.bin", dest, "", 0); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "payload" {
		t.Errorf("dest = %q, %v", data, err)
	}
	url, err := os.ReadFile(filepath.Join(dir, "curl-url.txt"))
	if err != nil || string(url) != "https://a.example/out.bin\n" {
		t.Errorf("curl was asked for %q, %v", url, err)
	}
}

func TestCurlUsesSafeFlags(t *testing.T) {
	// Not parallel: it changes PATH.
	withStubCurl(t, "payload")
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.bin")
	if _, _, err := curl(t.Context(), "https://a.example/out.bin?X-Amz-Signature=deadbeef", dest, "tok", 700); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(dir, "curl-config.txt"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(config)
	for _, want := range []string{
		`url = "https://a.example/out.bin?X-Amz-Signature=deadbeef"`,
		"globoff",
		`proto = "=http,https"`,
		`proto-redir = "=http,https"`,
		"speed-limit = 1",
		"speed-time = 30",
		"fail",
		"location",
		"limit-rate = 700",
		`oauth2-bearer = "tok"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("config is missing %q:\n%s", want, text)
		}
	}
	args, err := os.ReadFile(filepath.Join(dir, "curl-args.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), "X-Amz-Signature") {
		t.Errorf("the signed URL leaked into the curl arguments: %q", args)
	}
}

func TestCurlFailureLeavesNoPartialFile(t *testing.T) {
	// Not parallel: it changes PATH.
	dir := t.TempDir()
	script := filepath.Join(dir, "curl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 7\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dest := filepath.Join(dir, "x")
	t.Setenv("RLOCK_USE_CURL", "1")
	if got := fetchOne(t, download.Item{URL: "https://a.example/x"}, dir); got.Error == "" {
		t.Fatal("Fetch did not report the failing curl")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("a partial file was left at %s", dest)
	}
	parts, _ := filepath.Glob(filepath.Join(dir, "x*.part*"))
	if len(parts) != 0 {
		t.Errorf("leftover temp files: %v", parts)
	}
}

func TestFetchRefusesANonAddress(t *testing.T) {
	t.Parallel()
	if got := fetchOne(t, download.Item{URL: "not-a-url"}, t.TempDir()); got.Error == "" {
		t.Error("Fetch accepted a reference that is not an address")
	}
}
