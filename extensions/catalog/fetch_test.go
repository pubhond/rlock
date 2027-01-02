package catalog

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/download"
)

func TestCurlIsCheckedLikeAnyDownload(t *testing.T) {
	withStubCurl(t, "payload")
	t.Setenv("RLOCK_USE_CURL", "1")
	good := fmt.Sprintf("%x", sha256.Sum256([]byte("payload")))
	for name, tc := range map[string]struct {
		item  download.Item
		there string
		want  string
	}{
		"right":          {download.Item{SHA256: good, Size: 7}, "", ""},
		"wrong checksum": {download.Item{SHA256: strings.Repeat("a", 64)}, "", "checksum was wrong"},
		"wrong size":     {download.Item{Size: 8}, "", "expected 8"},
		"other file":     {download.Item{SHA256: good}, "mine", "left alone"},
	} {
		dir := t.TempDir()
		dest := filepath.Join(dir, "m.bin")
		if tc.there != "" {
			os.WriteFile(dest, []byte(tc.there), 0o644)
		}
		tc.item.URL = "https://a.example/m.bin"
		got := fetchOne(t, tc.item, dir)
		if tc.want == "" {
			if got.Error != "" || len(download.Records(dir)) != 1 {
				t.Errorf("%s: %+v, records %v", name, got, download.Records(dir))
			}
			continue
		}
		if !strings.Contains(got.Error, tc.want) {
			t.Errorf("%s: %+v, want %q", name, got, tc.want)
		}
		if data, _ := os.ReadFile(dest); string(data) != tc.there {
			t.Errorf("%s: the file became %q", name, data)
		}
	}
}

func TestCurlQuoteKeepsToOneLine(t *testing.T) {
	if got := curlQuote("a\nurl = \"b\"\r\\"); got != `"a\nurl = \"b\"\r\\"` {
		t.Errorf("curlQuote = %s", got)
	}
}

// The token goes to the Hub and never to the server that the Hub redirects to.
func TestGatedFiles(t *testing.T) {
	for _, way := range []string{"built-in", "curl"} {
		t.Run(way, func(t *testing.T) {
			t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
			t.Setenv("RLOCK_HF_TOKEN", "")
			t.Setenv("HF_TOKEN", "")
			if way == "curl" {
				if _, err := exec.LookPath("curl"); err != nil {
					t.Skip("no curl here")
				}
				t.Setenv("RLOCK_USE_CURL", "1")
			}
			var leaked string
			store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				leaked += r.Header.Get("Authorization")
				io.WriteString(w, "weights")
			}))
			defer store.Close()
			hub := withHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer hf_secret" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				http.Redirect(w, r, store.URL+"/blob", http.StatusFound)
			})
			item := download.Item{URL: hub.URL + "/org/name/resolve/main/m.bin"}
			if got := fetchOne(t, item, t.TempDir()); !strings.Contains(got.Error, "401") || !strings.Contains(got.Error, "HuggingFace token") {
				t.Errorf("without a token: %+v, want it to say what is missing", got)
			}
			if err := SetToken("huggingface", "hf_secret"); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if got := fetchOne(t, item, dir); got.Error != "" {
				t.Fatalf("with a token: %+v", got)
			}
			if data, _ := os.ReadFile(filepath.Join(dir, "m.bin")); string(data) != "weights" {
				t.Errorf("file = %q", data)
			}
			if leaked != "" {
				t.Errorf("the other server was sent %q", leaked)
			}
		})
	}
}

// Another process saves a token while this one waits for the file.
func TestSetTokenReadsAfterItLocked(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	unlock, err := lockTokenFile(tokenFile())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() { done <- SetToken("b", "2") }()
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(tokenFile(), []byte(`{"a":"1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, err := readTokens(); err != nil || got["a"] != "1" || got["b"] != "2" {
		t.Errorf("tokens = %v, %v, want both", got, err)
	}
}

func TestCurlDoesNotFollowLinksOut(t *testing.T) {
	withStubCurl(t, "payload")
	t.Setenv("RLOCK_USE_CURL", "1")
	outside, dir := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "m.bin.part")
	if err := os.WriteFile(victim, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	got := fetchOne(t, download.Item{Name: "sub/m.bin", URL: "https://a.example/m.bin"}, dir)
	if !strings.Contains(got.Error, "leads out of the folder") {
		t.Errorf("got %+v, want it refused", got)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "m.bin.part")); err != nil {
		t.Fatal(err)
	}
	if got := fetchOne(t, download.Item{Name: "m.bin", URL: "https://a.example/m.bin"}, dir); got.Error != "" {
		t.Errorf("got %+v, want the link replaced", got)
	}
	if data, _ := os.ReadFile(victim); string(data) != "mine" {
		t.Errorf("the file outside became %q", data)
	}
}
