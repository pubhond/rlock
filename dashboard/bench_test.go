package dashboard_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pubhond/rlock/dashboard"
	"github.com/pubhond/rlock/dashboard/dashtest"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/history/historytest"
)

func BenchmarkServer(b *testing.B) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	clock := func() time.Time { return now }
	dir := b.TempDir()
	config := filepath.Join(dir, "config.json")
	if err := os.WriteFile(config, []byte(`{"jobs": 2, "isolated": ["(\\S*/)?scripts/with-db\\.sh"]}`), 0o600); err != nil {
		b.Fatal(err)
	}
	store := history.Store{Dir: filepath.Join(dir, "history"), Now: clock}
	if err := historytest.Fill(store, historytest.Runs(10_000, now)); err != nil {
		b.Fatal(err)
	}
	h := dashtest.SignedIn(b, dashboard.Server{Store: store, LockRoot: filepath.Join(dir, "locks"), GlobalConfig: config, Now: clock})
	for name, path := range map[string]string{
		"RunsAll":    "/api/runs?days=30",
		"RunsRecent": "/api/runs?days=30&ended_within=3605s",
		"Waiting":    "/api/waiting",
		"Hours":      "/api/hours",
		"Advice":     "/api/advice",
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				w := httptest.NewRecorder()
				r := httptest.NewRequest("GET", path, nil)
				r.Host = "localhost"
				h.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					b.Fatalf("%s = %d: %s", path, w.Code, w.Body)
				}
			}
		})
	}
}
