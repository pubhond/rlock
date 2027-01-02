package paths

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pubhond/rlock/match"
)

// home has the folders sets, other, saved and drive/hf. drive counts as mounted.
func machine(t *testing.T, config, worker string) Machine {
	t.Helper()
	home := t.TempDir()
	for _, dir := range []string{"sets", "other", "saved", "drive/hf", "bare"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var cfg match.Config
	if err := json.Unmarshal([]byte(config), &cfg); err != nil {
		t.Fatal(err)
	}
	var settings map[string]map[string]string
	if err := json.Unmarshal([]byte(cmp.Or(worker, "null")), &settings); err != nil {
		t.Fatal(err)
	}
	m := Of(home, cfg, settings)
	m.device = func(dir string) (uint64, error) {
		switch {
		case dir == filepath.Join(home, "drive"):
			return 2, nil
		case dir == filepath.Join(home, "gone"):
			return 0, os.ErrNotExist
		}
		return 1, nil
	}
	return m
}

func TestEntries(t *testing.T) {
	t.Parallel()
	type want struct{ name, folder, write, projects, source, state string }
	for name, tc := range map[string]struct {
		config, worker string
		want           []want
	}{
		"nothing": {config: `{}`},
		"old settings": {
			config: `{"datasets_dir":"~/sets","downloads_dir":"~/saved"}`,
			worker: `{"*":{"RLOCK_CACHE_hf":"~/drive/hf","RLOCK_OTHER":"x"},"b":{"RLOCK_CACHE_Data.1":"~/other"},"a":{"RLOCK_CACHE_Data.1":"~/other","RLOCK_CACHE_hf":"~/drive/hf"}}`,
			want: []want{
				{"Data.1", "~/other", "shared", "a b", "RLOCK_CACHE_Data.1", "ok"},
				{"datasets", "~/sets", "none", "", "datasets_dir", "ok"},
				{"downloads", "~/saved", "project", "", "downloads_dir", "ok"},
				{"hf", "~/drive/hf", "shared", "", "RLOCK_CACHE_hf", "ok"},
			},
		},
		"worker.json wins over datasets_dir": {
			config: `{"datasets_dir":"~/sets"}`, worker: `{"*":{"RLOCK_DATASETS":"~/other"}}`,
			want: []want{{"datasets", "~/other", "none", "", "RLOCK_DATASETS", "ok"}},
		},
		"a cache that differs per project": {
			config: `{}`, worker: `{"*":{"RLOCK_CACHE_hf":"~/drive/hf"},"a":{"RLOCK_CACHE_hf":"~/other"}}`,
			want: []want{{"hf", "~/drive/hf", "shared", "", "RLOCK_CACHE_hf", "ok"}, {"hf", "~/other", "shared", "a", "RLOCK_CACHE_hf", "ok"}},
		},
		"new settings": {
			config: `{"paths":{"data":{"datasets":{"dir":"~/sets"},"downloads":{"dir":"~/saved"},"hf":{"dir":"~/drive/hf","write":"shared","mount":"~/drive"},"runs":{"dir":"~/other","write":"job","projects":["app","web.site"]}}}}`,
			want: []want{
				{"datasets", "~/sets", "none", "", "paths.data.datasets", "ok"},
				{"downloads", "~/saved", "project", "", "paths.data.downloads", "ok"},
				{"hf", "~/drive/hf", "shared", "", "paths.data.hf", "ok"},
				{"runs", "~/other", "job", "app web.site", "paths.data.runs", "ok"},
			},
		},
		"old and new that agree": {
			config: `{"datasets_dir":"~/sets/","downloads_dir":"~/saved","paths":{"data":{"datasets":{"dir":"~/sets"},"downloads":{"dir":"~/saved","write":"project"},"hf":{"dir":"~/drive/hf","write":"shared"}}}}`,
			worker: `{"*":{"RLOCK_CACHE_hf":"~/drive/hf"}}`,
			want: []want{
				{"datasets", "~/sets", "none", "", "paths.data.datasets, datasets_dir", "ok"},
				{"downloads", "~/saved", "project", "", "paths.data.downloads, downloads_dir", "ok"},
				{"hf", "~/drive/hf", "shared", "", "paths.data.hf, RLOCK_CACHE_hf", "ok"},
			},
		},
		"old and new that differ": {
			config: `{"datasets_dir":"~/sets","paths":{"data":{"datasets":{"dir":"~/other"}}}}`,
			want:   []want{{"datasets", "~/other", "none", "", "paths.data.datasets", "paths.data.datasets says ~/other and datasets_dir says ~/sets: one name"}},
		},
		"worker.json and new that differ": {
			config: `{"datasets_dir":"~/other","paths":{"data":{"datasets":{"dir":"~/other"}}}}`, worker: `{"*":{"RLOCK_DATASETS":"~/sets"}}`,
			want: []want{{"datasets", "~/other", "none", "", "paths.data.datasets", "paths.data.datasets says ~/other and RLOCK_DATASETS says ~/sets: one name"}},
		},
		"a cache is written by jobs": {
			config: `{"paths":{"data":{"hf":{"dir":"~/drive/hf"}}}}`, worker: `{"*":{"RLOCK_CACHE_hf":"~/drive/hf"}}`,
			want: []want{{"hf", "~/drive/hf", "none", "", "paths.data.hf", `paths.data.hf.write has to be "shared", because RLOCK_CACHE_hf names the folder too`}},
		},
		"missing": {
			config: `{"downloads_dir":"~/gone","paths":{"data":{"weights":{"dir":"~/gone/weights"}}}}`,
			want: []want{
				{"downloads", "~/gone", "project", "", "downloads_dir", "missing"},
				{"weights", "~/gone/weights", "none", "", "paths.data.weights", "missing"},
			},
		},
		"a file is no folder": {
			config: `{"paths":{"data":{"weights":{"dir":"~/file"}}}}`,
			want:   []want{{"weights", "~/file", "none", "", "paths.data.weights", "missing"}},
		},
		"not mounted": {
			config: `{"paths":{"data":{"a":{"dir":"~/bare","mount":"~/bare"},"b":{"dir":"~/gone/b","mount":"~/gone"},"c":{"dir":"~/drive/c","mount":"~/drive"}}}}`,
			want: []want{
				{"a", "~/bare", "none", "", "paths.data.a", "not mounted"},
				{"b", "~/gone/b", "none", "", "paths.data.b", "not mounted"},
				{"c", "~/drive/c", "none", "", "paths.data.c", "missing"},
			},
		},
		"the folder is outside its mount": {
			config: `{"paths":{"data":{"a":{"dir":"~/other","mount":"~/drive"}}}}`,
			want:   []want{{"a", "~/other", "none", "", "paths.data.a", "paths.data.a.mount is ~/drive, and the folder ~/other is not in it"}},
		},
		"fixed roles": {
			config: `{"paths":{"data":{"datasets":{"dir":"~/sets","write":"shared"},"downloads":{"dir":"~/saved","write":"none"}}}}`,
			want: []want{
				{"datasets", "~/sets", "shared", "", "paths.data.datasets", `paths.data.datasets.write has to be "none"`},
				{"downloads", "~/saved", "none", "", "paths.data.downloads", `paths.data.downloads.write has to be "project"`},
			},
		},
		"wrong values": {
			config: `{"datasets_dir":"sets","paths":{"data":{"Big":{"dir":"~/sets"},"a":{"dir":"sets"},"b":{"dir":"~/sets","write":"all"},"c":{"dir":"~/sets","projects":["a b"]},"d":{"dir":"~/sets","extensions":["No"]},"e":{"dir":"~/sets","env":"RLOCK_DIR"},"f":{"dir":"~/sets","env":"A-B"},"g":{},"h":{"dir":"~/sets","mount":"sets"}}}}`,
			want: []want{
				{"Big", "~/sets", "none", "", "paths.data.Big", `"Big" is not a name`},
				{"a", "sets", "none", "", "paths.data.a", `paths.data.a.dir needs a full path or one that starts with ~/, not "sets"`},
				{"b", "~/sets", "all", "", "paths.data.b", `paths.data.b.write is "all", and has to be one of none, shared, project, job`},
				{"c", "~/sets", "none", "a b", "paths.data.c", `paths.data.c.projects: "a b" is not a project name`},
				{"d", "~/sets", "none", "", "paths.data.d", `paths.data.d.extensions: "No" is not the name of an extension`},
				{"datasets", "sets", "none", "", "datasets_dir", `datasets_dir needs a full path or one that starts with ~/, not "sets"`},
				{"e", "~/sets", "none", "", "paths.data.e", `paths.data.e.env: "RLOCK_DIR" cannot be the name of a variable for jobs`},
				{"f", "~/sets", "none", "", "paths.data.f", `paths.data.f.env: "A-B" cannot be`},
				{"g", "", "none", "", "paths.data.g", "paths.data.g needs a dir"},
				{"h", "~/sets", "none", "", "paths.data.h", `paths.data.h.mount needs a full path`},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := machine(t, tc.config, tc.worker)
			if err := os.WriteFile(filepath.Join(m.Home, "file"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			short := func(s string) string { return strings.ReplaceAll(s, m.Home, "~") }
			got := m.Entries()
			if len(got) != len(tc.want) {
				t.Fatalf("%d entries, want %d: %+v", len(got), len(tc.want), got)
			}
			for i, w := range tc.want {
				e := got[i]
				is := want{e.Name, short(e.Folder), e.Write, strings.Join(e.Projects, " "), e.Source, short(e.State)}
				if !strings.HasPrefix(is.state, w.state) {
					t.Errorf("state of %s = %q, want %q", e.Name, is.state, w.state)
				}
				if is.state = w.state; is != w {
					t.Errorf("entry %d = %+v, want %+v", i, is, w)
				}
				if (e.Err() == nil) != (e.State == OK) {
					t.Errorf("%s: state %q with error %v", e.Name, e.State, e.Err())
				}
			}
		})
	}
}

func TestEntryKeepsTheWordsOfItsSetting(t *testing.T) {
	t.Parallel()
	m := machine(t, `{"datasets_dir":"~/gone","paths":{"data":{"hf":{"dir":"~/bare","mount":"~/bare"}}}}`, "")
	all := m.Entries()
	library, found := Find(all, Datasets)
	if want := "the folder " + filepath.Join(m.Home, "gone") + " from datasets_dir is not there"; !found || library.Err() == nil || library.Err().Error() != want {
		t.Errorf("datasets: %v %v, want %s", found, library.Err(), want)
	}
	if hf, _ := Find(all, "hf"); hf.Err() == nil || !strings.Contains(hf.Err().Error(), "nothing is mounted at ~/bare") {
		t.Errorf("hf: %v", hf.Err())
	}
	if _, found := Find(all, Downloads); found {
		t.Error("found downloads, which no setting names")
	}
	// What the other computer sends has only the state.
	if err := (Entry{State: Missing}).Err(); err == nil || err.Error() != Missing {
		t.Errorf("a sent entry: %v", err)
	}
}

func TestNoFolderIsMade(t *testing.T) {
	t.Parallel()
	m := machine(t, `{"datasets_dir":"~/gone/sets","paths":{"data":{"weights":{"dir":"~/gone/weights","mount":"~/gone"}}}}`, `{"*":{"RLOCK_CACHE_hf":"~/gone/hf"}}`)
	if got := m.Entries(); len(got) != 3 {
		t.Fatalf("entries = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(m.Home, "gone")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder of a missing path is there now: %v", err)
	}
}

func TestMountedLooksAtTheDevice(t *testing.T) {
	t.Parallel()
	m := Machine{Home: t.TempDir()}
	if m.mounted(m.Home) {
		t.Error("a new folder counts as a mount point")
	}
	if _, err := os.Stat("/proc/self"); err != nil {
		t.Skip("no /proc to compare with")
	}
	if !m.mounted("/proc") {
		t.Error("/proc does not count as a mount point")
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		want   []string
	}{
		"nothing": {config: `{}`},
		"fine":    {config: `{"paths":{"project_roots":["~/work/*","/mnt/big/src/*/*"],"projects":{"shop":"~/clients/acme/shop","acme.shop-2":"/srv/shop"}}}`},
		"projects": {
			config: `{"paths":{"projects":{"a b":"~/a","App":"~/app","app":"~/other","rel":"work/rel"}}}`,
			want:   []string{`"a b" is not a project name`, `"App" and "app" are the same name`, `paths.projects.rel needs a full path`},
		},
		"roots": {
			config: `{"paths":{"project_roots":["work/*","~/work","~/work/a*","~/work/*/src"]}}`,
			want:   []string{`paths.project_roots needs a full path or one that starts with ~/, not "work/*"`, `"~/work" needs a *`, `in "~/work/a*" a * has to stand for a whole folder name`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := machine(t, tc.config, "").Check()
			if len(got) != len(tc.want) {
				t.Fatalf("problems = %q, want %q", got, tc.want)
			}
			for i, want := range tc.want {
				if !strings.Contains(got[i], want) {
					t.Errorf("problem %d = %q, want %q", i, got[i], want)
				}
			}
		})
	}
}

// A cache may be called downloads or datasets, as before. It is a cache, and
// not the folder that rlock itself uses under that name.
func TestCacheWithTheNameOfARole(t *testing.T) {
	m := machine(t, `{}`, `{"app":{"RLOCK_CACHE_downloads":"~/cache/dl","RLOCK_CACHE_datasets":"~/cache/sets"}}`)
	all := m.Entries()
	if len(all) != 2 {
		t.Fatalf("entries = %+v", all)
	}
	for _, name := range []string{Downloads, Datasets} {
		if e, found := Find(all, name); found {
			t.Errorf("%s is %+v, and only a cache says so", name, e)
		}
	}

	m = machine(t, `{"downloads_dir":"~/dl","paths":{"data":{"datasets":{"dir":"~/sets"}}}}`, `{"app":{"RLOCK_CACHE_downloads":"~/cache/dl","RLOCK_CACHE_datasets":"~/cache/sets"}}`)
	all = m.Entries()
	for name, want := range map[string]string{Downloads: "dl", Datasets: "sets"} {
		e, found := Find(all, name)
		if !found || e.Folder != filepath.Join(m.Home, want) || e.Err() != nil && e.State != Missing {
			t.Errorf("%s = %+v, %v", name, e, e.Err())
		}
	}
	if len(all) != 4 {
		t.Errorf("entries = %+v", all)
	}
}
