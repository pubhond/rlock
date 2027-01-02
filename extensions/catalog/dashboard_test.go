package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/match"
)

// fakeProvider resolves any reference into one fixed entry, for endpoint tests.
type fakeProvider struct {
	name  string
	entry *Entry
}

func (f fakeProvider) Name() string { return f.name }
func (f fakeProvider) Resolve(context.Context, string) ([]File, error) {
	if f.entry != nil {
		return f.entry.Files, nil
	}
	return nil, nil
}
func (f fakeProvider) Describe(context.Context, string) (*Entry, error) {
	if f.entry == nil {
		return nil, nil
	}
	copy := *f.entry
	return &copy, nil
}

func registerFake() {
	Register(fakeProvider{
		name: "catalog-test",
		entry: &Entry{
			Name:        "described",
			Kind:        KindModel,
			Description: "a described model",
			Licence:     "mit",
			Source:      "fixed",
			Size:        7,
		},
	})
}

// catalogConfig writes a global config with the catalog feature on, and returns
// its path. The catalog routes are off unless this switch is set.
func catalogConfig(t *testing.T) string {
	t.Helper()
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{"features":{"catalog":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return config
}

// testServer is a dashboard with the catalog as its one extension.
type testServer struct {
	LockRoot     string
	CatalogDir   string
	GlobalConfig string
	Now          func() time.Time
	Approve      func(ctx context.Context, host, name string) error
}

func (s testServer) Handler() http.Handler {
	storeDir, now, approve = DefaultDir, time.Now, approveRequest
	if s.CatalogDir != "" {
		storeDir = func() string { return s.CatalogDir }
	}
	if s.Now != nil {
		now = s.Now
	}
	if s.Approve != nil {
		approve = s.Approve
	}
	return dashboard.Server{LockRoot: s.LockRoot, GlobalConfig: s.GlobalConfig, Now: s.Now, Extensions: func(h ext.Host) *ext.Set {
		// A broken or missing config leaves the catalog off.
		cfg, _ := match.Load(s.GlobalConfig, "")
		return ext.Load(cfg, s.GlobalConfig, []ext.Bundled{Extension}, h, ext.Taken{})
	}}.Handler()
}

// catalogServer builds a handler with a temp catalog dir, no remote hosts, and
// the catalog feature switched on.
func catalogServer(t *testing.T) http.Handler {
	t.Helper()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	return testServer{
		LockRoot:     t.TempDir(),
		CatalogDir:   t.TempDir(),
		GlobalConfig: catalogConfig(t),
		Now:          func() time.Time { return now },
	}.Handler()
}

func request(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1:7373"+path, strings.NewReader(body))
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(dashboard.PageHeader, "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func getJSON(t *testing.T, h http.Handler, path string, into any) {
	t.Helper()
	rec := request(t, h, "GET", path, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
		t.Fatalf("GET %s: %s", path, err)
	}
}

type listedEntry struct {
	Name      string   `json:"name"`
	Provider  string   `json:"provider"`
	Licence   string   `json:"licence"`
	Size      int64    `json:"size"`
	Available []string `json:"available"`
}

type listedCatalog struct {
	Entries []listedEntry `json:"entries"`
	Error   string        `json:"error"`
}

func TestCatalogProviders(t *testing.T) {
	registerFake()
	var providers []string
	getJSON(t, catalogServer(t), "/api/ext/catalog/providers", &providers)
	for _, want := range []string{"http", "catalog-test"} {
		if !contains(providers, want) {
			t.Errorf("providers = %v, want %q among them", providers, want)
		}
	}
}

func TestCatalogAddAndList(t *testing.T) {
	registerFake()
	h := catalogServer(t)
	tests := map[string]struct {
		body     string
		want     int
		name     string
		provider string
	}{
		"resolves and stores":      {body: `{"name":"resnet","provider":"catalog-test","ref":"resnet-50"}`, want: http.StatusOK, name: "resnet", provider: "catalog-test"},
		"keeps the described name": {body: `{"name":"","provider":"catalog-test","ref":"x"}`, want: http.StatusOK, name: "described", provider: "catalog-test"},
		"unknown provider":         {body: `{"name":"x","provider":"nope","ref":"x"}`, want: http.StatusBadRequest},
		"http derives the name":    {body: `{"provider":"","ref":"https://x.example/no.bin","licence":"cc0"}`, want: http.StatusOK, name: "no.bin", provider: "http"},
		"no licence":               {body: `{"provider":"http","ref":"https://x.example/other.bin"}`, want: http.StatusBadRequest},
		"bad library name":         {body: `{"name":"Not A Name","provider":"catalog-test","ref":"x"}`, want: http.StatusBadRequest},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			rec := request(t, h, "POST", "/api/ext/catalog/entries", tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			if tc.want != http.StatusOK {
				return
			}
			var got Entry
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Name != tc.name || got.Provider != tc.provider || got.Added.IsZero() {
				t.Errorf("stored = %+v", got)
			}
			if tc.provider == "catalog-test" && (got.Licence != "mit" || got.Size != 7) {
				t.Errorf("described fields were lost: %+v", got)
			}
		})
	}
	var listed listedCatalog
	getJSON(t, h, "/api/ext/catalog/entries", &listed)
	if listed.Error != "" {
		t.Fatalf("list error = %q", listed.Error)
	}
	if len(listed.Entries) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(listed.Entries), listed.Entries)
	}
	for _, entry := range listed.Entries {
		if entry.Available == nil {
			t.Errorf("%s has available nil, want an empty list", entry.Name)
		}
	}
}

func TestCatalogAvailability(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	script := "#!/bin/sh\necho '{\"folder\":\"/d\",\"datasets\":[{\"name\":\"a-set\",\"state\":\"ready\",\"sources\":[\"here\"]},{\"name\":\"half\",\"state\":\"downloading\",\"sources\":[\"here\"]},{\"name\":\"clash\",\"state\":\"ready\",\"sources\":[\"there\"]}]}'\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	config := filepath.Join(home, "config.json")
	if err := os.WriteFile(config, []byte(`{"features":{"catalog":true,"datasets":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "remote.json"), []byte(`{"host":"pc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	catalogDir := t.TempDir()
	store := Store{Dir: catalogDir}
	for _, entry := range []Entry{
		{Name: "a-set", Kind: KindDataset, Source: "here"},
		{Name: "half", Kind: KindDataset, Source: "here"},
		{Name: "clash", Kind: KindDataset, Source: "here"},
		{Name: "elsewhere", Kind: KindModel},
	} {
		if err := store.Put(entry); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	h := testServer{LockRoot: t.TempDir(), CatalogDir: catalogDir, GlobalConfig: config, Now: func() time.Time { return now }}.Handler()
	var listed listedCatalog
	getJSON(t, h, "/api/ext/catalog/entries", &listed)
	if listed.Error != "" {
		t.Fatalf("list error = %q", listed.Error)
	}
	byName := map[string][]string{}
	for _, entry := range listed.Entries {
		byName[entry.Name] = entry.Available
	}
	if got := byName["a-set"]; !contains(got, "pc") {
		t.Errorf("a-set available = %v, want [pc]", got)
	}
	for _, name := range []string{"half", "clash", "elsewhere"} {
		if got := byName[name]; len(got) != 0 {
			t.Errorf("%s available = %v, want none", name, got)
		}
	}
}

func TestConfigEndpoint(t *testing.T) {
	registerFake()
	home := t.TempDir()
	t.Setenv("HOME", home)
	config := filepath.Join(home, "config.json")
	if err := os.WriteFile(config, []byte(`{"features":{"catalog":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "remote.json"), []byte(`{"host":"pc","hosts":["pc","gpu"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := testServer{LockRoot: t.TempDir(), CatalogDir: t.TempDir(), GlobalConfig: config}.Handler()
	var got struct {
		Hosts     []string `json:"hosts"`
		Providers []string `json:"providers"`
		TokenSet  bool     `json:"tokenSet"`
	}
	getJSON(t, h, "/api/ext/catalog/config", &got)
	if !contains(got.Hosts, "pc") || !contains(got.Hosts, "gpu") {
		t.Errorf("hosts = %v, want pc and gpu", got.Hosts)
	}
	if !contains(got.Providers, "catalog-test") {
		t.Errorf("providers = %v, want catalog-test", got.Providers)
	}
	if got.TokenSet {
		t.Error("tokenSet = true before a token was stored")
	}
}

func TestConfigToken(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("HF_TOKEN", "")
	t.Setenv("RLOCK_HF_TOKEN", "")
	h := catalogServer(t)
	// A token is stored and never returned.
	rec := request(t, h, "POST", "/api/ext/catalog/token", `{"provider":"huggingface","token":"hf_secret_value"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) || strings.Contains(rec.Body.String(), "hf_secret_value") {
		t.Fatalf("set = %d %s", rec.Code, rec.Body)
	}
	if got, _ := Token("huggingface"); got != "hf_secret_value" {
		t.Errorf("Token = %q, want the stored value", got)
	}
	var config struct {
		TokenSet    bool   `json:"tokenSet"`
		TokenSource string `json:"tokenSource"`
	}
	getJSON(t, h, "/api/ext/catalog/config", &config)
	if !config.TokenSet || config.TokenSource != "file" {
		t.Errorf("config = %+v, want a token from the file", config)
	}
	// Clearing the token reports tokenSet false.
	rec = request(t, h, "POST", "/api/ext/catalog/token", `{"provider":"huggingface","token":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear = %d %s", rec.Code, rec.Body)
	}
	getJSON(t, h, "/api/ext/catalog/config", &config)
	if config.TokenSet || config.TokenSource != "" {
		t.Errorf("config = %+v, want no token after clearing", config)
	}
}

func TestTokenDoesNotPolluteCatalog(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The token lives beside the catalog directory, so the store never lists it.
	dir := DefaultDir()
	h := testServer{LockRoot: t.TempDir(), CatalogDir: dir, GlobalConfig: catalogConfig(t)}.Handler()
	if rec := request(t, h, "POST", "/api/ext/catalog/token", `{"provider":"huggingface","token":"secret"}`); rec.Code != http.StatusOK {
		t.Fatalf("set token = %d: %s", rec.Code, rec.Body)
	}
	var listed listedCatalog
	getJSON(t, h, "/api/ext/catalog/entries", &listed)
	if len(listed.Entries) != 0 {
		t.Fatalf("the token file leaked into the catalog: %+v", listed.Entries)
	}
}

func TestCatalogFeatureOff(t *testing.T) {
	registerFake()
	h := testServer{LockRoot: t.TempDir(), CatalogDir: t.TempDir()}.Handler()
	for _, path := range []string{"entries", "config", "providers"} {
		if rec := request(t, h, "GET", "/api/ext/catalog/"+path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s with the catalog off = %d, want %d", path, rec.Code, http.StatusNotFound)
		}
	}
	if rec := request(t, h, "GET", "/ext/catalog/script.js", ""); rec.Code != http.StatusNotFound {
		t.Errorf("the script with the catalog off = %d, want %d", rec.Code, http.StatusNotFound)
	}
	var shown []any
	getJSON(t, h, "/api/extensions", &shown)
	if len(shown) != 0 {
		t.Errorf("extensions with the catalog off = %v, want none", shown)
	}
	if rec := request(t, h, "POST", "/api/ext/catalog/entries", `{"name":"x","provider":"catalog-test","ref":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("POST catalog off = %d, want %d", rec.Code, http.StatusNotFound)
	}
	if rec := request(t, h, "POST", "/api/ext/catalog/token", `{"provider":"huggingface","token":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("POST token off = %d, want %d", rec.Code, http.StatusNotFound)
	}
}

func TestFeaturesEndpoint(t *testing.T) {
	h := testServer{LockRoot: t.TempDir()}.Handler()
	var off struct {
		Catalog  bool `json:"catalog"`
		Datasets bool `json:"datasets"`
	}
	getJSON(t, h, "/api/features", &off)
	if off.Catalog || off.Datasets {
		t.Errorf("features = %+v, want catalog and datasets off by default", off)
	}
	var on struct {
		Catalog bool `json:"catalog"`
	}
	getJSON(t, catalogServer(t), "/api/features", &on)
	if !on.Catalog {
		t.Errorf("features = %+v, want catalog on", on)
	}
}

func TestCatalogContentType(t *testing.T) {
	registerFake()
	h := catalogServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "http://127.0.0.1:7373/api/ext/catalog/entries", strings.NewReader(`{"name":"x","provider":"catalog-test","ref":"x"}`))
	req.Header.Set(dashboard.PageHeader, "1")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("POST without Content-Type = %d, want %d", rec.Code, http.StatusUnsupportedMediaType)
	}
}

func TestCatalogCSRF(t *testing.T) {
	registerFake()
	h := catalogServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "http://127.0.0.1:7373/api/ext/catalog/entries", strings.NewReader(`{"name":"x","provider":"catalog-test","ref":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestCatalogHostDown(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in\n  *\" off \"*) exit 255 ;;\n  *) echo '{\"folder\":\"/pc\",\"datasets\":[{\"name\":\"a-set\",\"disk_bytes\":7}]}' ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	config := filepath.Join(home, "config.json")
	if err := os.WriteFile(config, []byte(`{"features":{"catalog":true,"datasets":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "remote.json"), []byte(`{"host":"off","hosts":["off","pc"],"projects":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	catalogDir := t.TempDir()
	store := Store{Dir: catalogDir}
	if err := store.Put(Entry{Name: "a-set", Kind: KindDataset}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	h := testServer{LockRoot: t.TempDir(), CatalogDir: catalogDir, GlobalConfig: config, Now: func() time.Time { return now }}.Handler()
	var listed struct {
		Entries []listedEntry `json:"entries"`
		Hosts   []struct {
			Host  string `json:"host"`
			Error string `json:"error"`
		} `json:"hosts"`
		Error             string `json:"error"`
		AvailabilityError string `json:"availabilityError"`
	}
	getJSON(t, h, "/api/ext/catalog/entries", &listed)
	if listed.Error != "" {
		t.Errorf("catalog error = %q, want none when the entries loaded", listed.Error)
	}
	if listed.AvailabilityError == "" {
		t.Error("availability error = \"\", want the default host's failure")
	}
	if len(listed.Hosts) != 2 || listed.Hosts[0].Host != "off" || listed.Hosts[0].Error == "" || listed.Hosts[1].Host != "pc" || listed.Hosts[1].Error != "" {
		t.Fatalf("hosts = %+v, want off (down) and pc (up)", listed.Hosts)
	}
	for _, entry := range listed.Entries {
		if entry.Name == "a-set" && !contains(entry.Available, "pc") {
			t.Errorf("a-set available = %v, want pc even though the default host is down", entry.Available)
		}
	}
}

func TestCatalogCorruptEntryStillServes(t *testing.T) {
	catalogDir := t.TempDir()
	store := Store{Dir: catalogDir}
	if err := store.Put(Entry{Name: "good", Kind: KindModel}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catalogDir, "bad.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := testServer{LockRoot: t.TempDir(), CatalogDir: catalogDir, GlobalConfig: catalogConfig(t)}.Handler()
	var listed struct {
		Entries   []listedEntry `json:"entries"`
		Error     string        `json:"error"`
		ReadError string        `json:"readError"`
	}
	getJSON(t, h, "/api/ext/catalog/entries", &listed)
	if listed.Error != "" {
		t.Errorf("catalog error = %q, want none", listed.Error)
	}
	if listed.ReadError == "" {
		t.Error("readError = \"\", want the corrupt entry's error")
	}
	if len(listed.Entries) != 1 || listed.Entries[0].Name != "good" {
		t.Errorf("entries = %+v, want the good entry still served", listed.Entries)
	}
}

func TestConfigTokenSource(t *testing.T) {
	registerFake()
	tests := map[string]struct {
		env        map[string]string
		set        string
		wantSet    bool
		wantSource string
	}{
		"none":        {wantSet: false, wantSource: ""},
		"stored":      {set: "hf_secret", wantSet: true, wantSource: "file"},
		"environment": {env: map[string]string{"HF_TOKEN": "hf_env"}, wantSet: true, wantSource: "env"},
		"rlock env":   {env: map[string]string{"RLOCK_HF_TOKEN": "hf_rlock"}, wantSet: true, wantSource: "env"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
			t.Setenv("HF_TOKEN", "")
			t.Setenv("RLOCK_HF_TOKEN", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			h := catalogServer(t)
			if tc.set != "" {
				if rec := request(t, h, "POST", "/api/ext/catalog/token", `{"provider":"huggingface","token":"`+tc.set+`"}`); rec.Code != http.StatusOK {
					t.Fatalf("set = %d %s", rec.Code, rec.Body)
				}
			}
			var got struct {
				TokenSet    bool   `json:"tokenSet"`
				TokenSource string `json:"tokenSource"`
			}
			getJSON(t, h, "/api/ext/catalog/config", &got)
			if got.TokenSet != tc.wantSet || got.TokenSource != tc.wantSource {
				t.Errorf("config = %+v, want set %t source %q", got, tc.wantSet, tc.wantSource)
			}
		})
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestCatalogAddKeepsTheOther(t *testing.T) {
	registerFake()
	h := catalogServer(t)
	if rec := request(t, h, "POST", "/api/ext/catalog/entries", `{"name":"same","provider":"catalog-test","ref":"x"}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	rec := request(t, h, "POST", "/api/ext/catalog/entries", `{"name":"same","provider":"http","ref":"https://x.example/a.bin","licence":"cc0"}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want %d: %s", rec.Code, http.StatusConflict, rec.Body)
	}
}

// The page asks again right after an approval, so the answer must not be the
// one from before it.
func TestApproveShowsAtOnce(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	answer := filepath.Join(home, "answer.json")
	say := func(state string) {
		if err := os.WriteFile(answer, []byte(`{"folder":"/d","requests":[{"name":"big","state":"`+state+`"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	say("approval")
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\ncat '"+answer+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	config := filepath.Join(home, "config.json")
	for file, text := range map[string]string{config: `{"features":{"catalog":true,"datasets":true}}`, filepath.Join(home, "remote.json"): `{"host":"pc"}`} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	h := testServer{LockRoot: t.TempDir(), CatalogDir: t.TempDir(), GlobalConfig: config, Now: func() time.Time { return now }, Approve: func(_ context.Context, host, name string) error {
		if host != "pc" || name != "big" {
			t.Errorf("approved %s on %s", name, host)
		}
		say("queued")
		return nil
	}}.Handler()
	state := func() string {
		var listed struct {
			Entries []struct{ State string }
		}
		getJSON(t, h, "/api/ext/catalog/entries", &listed)
		if len(listed.Entries) != 1 {
			t.Fatalf("entries = %+v", listed.Entries)
		}
		return listed.Entries[0].State
	}
	if got := state(); got != "approval" {
		t.Fatalf("state = %q, want approval", got)
	}
	if rec := request(t, h, "POST", "/api/ext/catalog/approve", `{"name":"big","host":"pc"}`); rec.Code != http.StatusOK {
		t.Fatalf("approve = %d: %s", rec.Code, rec.Body)
	}
	if got := state(); got != "queued" {
		t.Errorf("state after approving = %q, want queued", got)
	}
}
