package dashboard

import (
	"testing"

	"github.com/pubhond/rlock/catalog"
	"github.com/pubhond/rlock/remote"
)

func TestRows(t *testing.T) {
	hosts := []remote.HostAvailability{
		{Host: "pc", Datasets: []remote.Dataset{
			{Name: "a", State: remote.DatasetReady},
			{Name: "llama", State: remote.DatasetIncomplete},
		}, Requests: []remote.Request{
			{Name: "llama", State: remote.RequestDownloading, Done: 42, Total: 100},
			{Name: "gone", State: remote.RequestReady},
			{Name: "wanted", State: remote.RequestQueued},
		}},
		{Host: "other", Datasets: []remote.Dataset{{Name: "a", State: remote.DatasetReady}, {Name: "llama", State: remote.DatasetReady}}},
	}
	got := map[string]catalogEntry{}
	for _, r := range rows([]catalog.Entry{{Name: "Llama"}, {Name: "unused"}}, hosts) {
		got[r.Name] = r
	}
	for name, want := range map[string]string{
		"Llama":  "downloading 42% to pc, ready on 1",
		"a":      "ready on 2 hosts",
		"wanted": "queued for pc",
		"unused": "not synced",
	} {
		if got[name].Summary != want {
			t.Errorf("%s: %q, want %q", name, got[name].Summary, want)
		}
	}
	if len(got) != 4 {
		t.Errorf("%d rows, want 4: one removed from the library must not come back", len(got))
	}
	if hosts := got["Llama"].Available; len(hosts) != 1 || hosts[0] != "other" {
		t.Errorf("available = %v: a half downloaded one is not available", hosts)
	}
}
