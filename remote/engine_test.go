package remote_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pubhond/rlock/remote"
)

type engineStand struct {
	stand
	bin string
}

func newEngineStand(t *testing.T, worker map[string]map[string]string) engineStand {
	t.Helper()
	fake, err := filepath.Abs("testdata/fake-engine")
	if err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := engineStand{bin: t.TempDir()}
	s.docker = s.bin
	s.cleanup.Home, s.cleanup.Now = home, time.Now()
	for _, name := range []string{"podman", "docker"} {
		if err := os.Symlink(fake, filepath.Join(s.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if worker != nil {
		data, err := json.Marshal(worker)
		if err != nil {
			t.Fatal(err)
		}
		s.write(t, ".config/rlock/worker.json", string(data), 0)
	}
	t.Setenv("PATH", s.bin+":/usr/bin:/bin")
	t.Setenv("RLOCK_CONTAINER_ENGINE", "")
	return s
}

func (s *engineStand) load(t *testing.T) {
	t.Helper()
	c, _, err := remote.NewCleanup(s.cleanup.Home)
	if err != nil {
		t.Fatal(err)
	}
	c.Used, c.Limit = 1, 2
	s.cleanup = c
}

func (s engineStand) find(t *testing.T) []string {
	t.Helper()
	found, err := s.cleanup.Find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range found {
		names = append(names, l.Name)
	}
	return names
}

func TestCleanupEngineSetting(t *testing.T) {
	for name, tc := range map[string]struct {
		all, project, env string
		engine, program   string
		wrong             bool
	}{
		"omitted":                    {program: "docker"},
		"podman":                     {all: "podman", engine: "podman", program: "podman"},
		"docker":                     {all: "docker", engine: "docker", program: "docker"},
		"from the environment":       {env: "podman", engine: "podman", program: "podman"},
		"environment goes first":     {all: "docker", env: "podman", engine: "podman", program: "podman"},
		"a project does not turn it": {project: "podman", program: "docker"},
		"unknown":                    {all: "containerd", wrong: true},
		"a command is not an engine": {env: "podman; true", wrong: true},
	} {
		t.Run(name, func(t *testing.T) {
			worker := map[string]map[string]string{"*": {"RLOCK_CLEANUP": "daily"}, "app": {}}
			if tc.all != "" {
				worker["*"]["RLOCK_CONTAINER_ENGINE"] = tc.all
			}
			if tc.project != "" {
				worker["app"]["RLOCK_CONTAINER_ENGINE"] = tc.project
			}
			s := newEngineStand(t, worker)
			t.Setenv("RLOCK_CONTAINER_ENGINE", tc.env)
			c, daily, err := remote.NewCleanup(s.cleanup.Home)
			if tc.wrong {
				if err == nil || !strings.Contains(err.Error(), "RLOCK_CONTAINER_ENGINE") {
					t.Errorf("err = %v, want one that names the setting", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Engine != tc.engine || c.Docker != filepath.Join(s.bin, tc.program) || !daily || c.UVLimit != 0 {
				t.Errorf("got %+v, daily %v", c, daily)
			}
		})
	}
}

func TestCleanupWithoutEngineIsUnchanged(t *testing.T) {
	s := newEngineStand(t, map[string]map[string]string{"*": {}})
	s.load(t)
	old := s.cleanup.Now.Add(-2 * day)
	keep := map[string]string{"team.keep": "true", "rlock.keep": "true"}
	s.answer(t, "container", []any{map[string]any{"Id": "id-test", "Name": "/test", "Created": old, "State": map[string]any{"Status": "exited", "FinishedAt": old}, "Config": map[string]any{"Labels": keep}}})
	s.answer(t, "network", []any{map[string]any{"Id": "id-net", "Name": "net", "Created": old, "Labels": keep}})
	s.answer(t, "image", []any{map[string]any{"Id": "sha256:layer", "Size": 7, "Created": "", "Config": map[string]any{"Labels": keep}}})
	s.answer(t, "volume", []any{map[string]any{"Name": "data", "CreatedAt": old, "Labels": map[string]string{"com.docker.volume.anonymous": "", "rlock.keep": "true"}}})
	s.write(t, ".cache/uv/CACHEDIR.TAG", "", 0)
	s.write(t, ".cache/uv/archive-v0/a", "x", 0)
	if got, want := s.find(t), []string{"container test", "network net", "image sha256:layer", "volume data"}; !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	want := `docker ps -aq --no-trunc
docker inspect --type container one
docker network ls -q --no-trunc --filter type=custom
docker inspect --type network one
docker images -q --no-trunc --filter dangling=true
docker inspect --type image one
docker volume ls -q --filter dangling=true
docker inspect --type volume one
`
	if got := s.calls(t); got != want {
		t.Errorf("calls:\n%swant:\n%s", got, want)
	}
}

func TestCleanupPodman(t *testing.T) {
	s := newEngineStand(t, map[string]map[string]string{"*": {"RLOCK_CONTAINER_ENGINE": "podman", "RLOCK_CLEANUP_KEEP": "database", "RLOCK_CLEANUP_KEEP_LABELS": "team.keep"}})
	s.load(t)
	old, recent := s.cleanup.Now.Add(-2*day), s.cleanup.Now.Add(-time.Hour)
	keep := map[string]string{"team.keep": "true"}
	container := func(name, status, network string, more map[string]any) map[string]any {
		ct := map[string]any{
			"Id": "id-" + name, "Name": name, "Image": "image-" + name, "ImageName": "localhost/" + name, "Created": old, "IsInfra": false,
			"State":           map[string]any{"Status": status, "FinishedAt": old},
			"HostConfig":      map[string]any{"RestartPolicy": map[string]any{"Name": "no", "MaximumRetryCount": 0}},
			"NetworkSettings": map[string]any{"Networks": map[string]any{network: map[string]any{}}},
			"Config":          map[string]any{"Labels": nil},
		}
		for k, v := range more {
			ct[k] = v
		}
		return ct
	}
	network := func(name string, created time.Time, labels map[string]string) map[string]any {
		return map[string]any{"id": "id-" + name, "name": name, "created": created, "labels": labels, "driver": "bridge"}
	}
	image := func(id string, created time.Time, labels map[string]string) map[string]any {
		return map[string]any{"Id": id, "Size": 7, "Created": created, "Labels": labels, "Config": map[string]any{"Labels": labels}}
	}
	s.answer(t, "container", []any{
		container("exited", "exited", "a", nil),
		container("stopped", "stopped", "a", nil),
		container("configured", "configured", "a", map[string]any{"State": map[string]any{"Status": "configured", "FinishedAt": time.Time{}}}),
		container("running", "running", "used", nil),
		container("database", "exited", "a", nil),
		container("infra", "exited", "a", map[string]any{"IsInfra": true}),
		container("labelled", "exited", "a", map[string]any{"Config": map[string]any{"Labels": keep}}),
		container("rlock-job", "exited", "a", map[string]any{"Config": map[string]any{"Labels": map[string]string{"team.keep": "true", "managed-by": "rlock"}}}),
	})
	s.answer(t, "network", []any{
		network("podman", old, nil), network("podman-default-kube-network", old, nil), network("kept", old, keep),
		network("used", old, nil), network("new", recent, nil), network("left", old, nil),
	})
	s.answer(t, "image", []any{
		image("base", old, keep), image("other", old, map[string]string{"rlock.keep": "true"}), image("image-running", old, nil),
		image("fresh", recent, nil), image("not-kept", old, map[string]string{"rlock.keep": "false"}), image("layer", old, nil),
	})
	s.answer(t, "volume", []any{
		map[string]any{"Name": "unnamed", "CreatedAt": old, "Labels": map[string]string{}, "Anonymous": true},
		map[string]any{"Name": "unnamed-new", "CreatedAt": recent, "Anonymous": true},
		map[string]any{"Name": "unnamed-kept", "CreatedAt": old, "Labels": keep, "Anonymous": true},
		map[string]any{"Name": "named", "CreatedAt": old, "Labels": nil},
	})
	want := []string{"container exited", "container stopped", "container configured", "container rlock-job", "network left", "image not-kept", "image layer", "volume unnamed"}
	if got := s.find(t); !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	if err := s.cleanup.Apply(t.Context(), func(line string) { t.Log(line) }); err != nil {
		t.Fatal(err)
	}
	var removed []string
	for line := range strings.Lines(s.calls(t)) {
		if strings.Contains(line, "rm") {
			removed = append(removed, strings.TrimSpace(line))
		}
		if !strings.HasPrefix(line, "podman ") {
			t.Errorf("another engine was called: %s", line)
		}
	}
	wantCalls := []string{"podman rm id-exited", "podman rm id-stopped", "podman rm id-configured", "podman rm id-rlock-job", "podman network rm id-left", "podman rmi not-kept", "podman rmi layer", "podman volume rm unnamed"}
	if !slices.Equal(removed, wantCalls) {
		t.Errorf("removed with %q, want %q", removed, wantCalls)
	}
}

func TestCleanupDockerChosenKeepsLabels(t *testing.T) {
	s := newEngineStand(t, map[string]map[string]string{"*": {"RLOCK_CONTAINER_ENGINE": "docker"}})
	s.load(t)
	old := s.cleanup.Now.Add(-2 * day)
	keep := map[string]string{"rlock.keep": "true"}
	s.answer(t, "network", []any{map[string]any{"Id": "a", "Name": "kept", "Created": old, "Labels": keep}, map[string]any{"Id": "b", "Name": "left", "Created": old}})
	s.answer(t, "image", []any{map[string]any{"Id": "sha256:base", "Config": map[string]any{"Labels": keep}}, map[string]any{"Id": "sha256:layer", "Created": s.cleanup.Now}})
	s.answer(t, "volume", []any{map[string]any{"Name": "named", "CreatedAt": old, "Anonymous": true}, map[string]any{"Name": "unnamed", "CreatedAt": old, "Labels": map[string]string{"com.docker.volume.anonymous": ""}}})
	if got, want := s.find(t), []string{"network left", "image sha256:layer", "volume unnamed"}; !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	if !strings.Contains(s.calls(t), "docker network ls -q --no-trunc --filter type=custom\n") {
		t.Error("the default networks of Docker were not left out")
	}
}

func TestCleanupEngineProblems(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		s := newEngineStand(t, map[string]map[string]string{"*": {"RLOCK_CONTAINER_ENGINE": "podman"}})
		if err := os.Remove(filepath.Join(s.bin, "podman")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", s.bin)
		s.load(t)
		if _, err := s.cleanup.Find(t.Context()); err == nil || !strings.Contains(err.Error(), "podman") {
			t.Errorf("Find = %v, want an error about podman", err)
		}
	})
	t.Run("down", func(t *testing.T) {
		s := newEngineStand(t, map[string]map[string]string{"*": {"RLOCK_CONTAINER_ENGINE": "podman"}})
		s.load(t)
		s.write(t, "x", "", 0)
		if err := os.WriteFile(filepath.Join(s.bin, "broken"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.cleanup.Find(t.Context()); err == nil || err.Error() != "podman ps: Error: podman is down" {
			t.Errorf("Find = %v", err)
		}
	})
}

func TestCleanupUVSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		gb, dir string
		limit   int64
		wrong   bool
	}{
		"omitted":             {},
		"folder without a GB": {dir: "/srv/uv"},
		"limit":               {gb: "1.5", limit: 3 << 29},
		"limit and folder":    {gb: "2", dir: "/srv/uv", limit: 2 << 30},
		"relative folder":     {gb: "2", dir: "uv", wrong: true},
		"zero":                {gb: "0", wrong: true},
		"not a number":        {gb: "NaN", wrong: true},
		"far too much":        {gb: "1e300", wrong: true},
		"a word":              {gb: "on", wrong: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newEngineStand(t, map[string]map[string]string{"*": {"RLOCK_CLEANUP_UV_GB": tc.gb, "RLOCK_CLEANUP_UV_DIR": tc.dir}})
			c, _, err := remote.NewCleanup(s.cleanup.Home)
			if (err != nil) != tc.wrong {
				t.Fatalf("err = %v, want one: %v", err, tc.wrong)
			}
			if tc.wrong {
				return
			}
			dir := tc.dir
			if dir == "" {
				dir = filepath.Join(s.cleanup.Home, ".cache/uv")
			}
			if tc.limit == 0 {
				dir = ""
			}
			if c.UVLimit != tc.limit || c.UV != dir || c.Engine != "" {
				t.Errorf("got %+v", c)
			}
		})
	}
}

func TestCleanupUVCache(t *testing.T) {
	const block = 8192
	for name, tc := range map[string]struct {
		limit          int64
		untagged, busy bool
		locked, linked bool
		status, source string
		listed, want   bool
	}{
		"off":                       {limit: 0},
		"within the limit":          {limit: 100 * block},
		"over it":                   {limit: block, listed: true, want: true},
		"behind a link":             {limit: block, linked: true, listed: true, want: true},
		"not a uv cache":            {limit: block, untagged: true},
		"a job runs":                {limit: block, busy: true, listed: true},
		"uv runs":                   {limit: block, locked: true, listed: true},
		"a container uses it":       {limit: block, status: "running", source: "uv"},
		"a container uses above it": {limit: block, status: "running", source: "."},
		"a container uses another":  {limit: block, status: "running", source: "uv-other", listed: true, want: true},
		"a stopped container":       {limit: block, status: "exited", source: "uv", listed: true, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newEngineStand(t, map[string]map[string]string{"*": {"RLOCK_CONTAINER_ENGINE": "podman"}})
			s.load(t)
			caches := filepath.Join(s.cleanup.Home, "caches")
			s.cleanup.UV, s.cleanup.UVLimit = filepath.Join(caches, "uv"), tc.limit
			if !tc.untagged {
				s.write(t, "caches/uv/CACHEDIR.TAG", "", 0)
			}
			lock := s.write(t, "caches/uv/.lock", "", 0)
			wheel := s.write(t, "caches/uv/wheels-v5/torch", "x", 0)
			archive := s.write(t, "caches/uv/archive-v0/torch/lib.so", strings.Repeat("x", 4*block), 0)
			mine := s.write(t, "caches/uv/notes/a", "x", 0)
			if tc.linked {
				s.cleanup.UV = filepath.Join(caches, "link")
				if err := os.Symlink(filepath.Join(caches, "uv"), s.cleanup.UV); err != nil {
					t.Fatal(err)
				}
			}
			if tc.busy {
				s.write(t, ".cache/rlock/jobs/"+otherJobID+"/src", "", time.Minute)
			}
			if tc.locked {
				f, err := os.Open(lock)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
					t.Fatal(err)
				}
			}
			if tc.status != "" {
				s.answer(t, "container", []any{map[string]any{"Id": "c", "Name": "c", "Created": s.cleanup.Now, "State": map[string]any{"Status": tc.status}, "Mounts": []any{map[string]any{"Source": filepath.Join(caches, tc.source)}}}})
			}
			found := s.find(t)
			if got := slices.Equal(found, []string{"uv downloads in " + s.cleanup.UV}); got != tc.listed || !tc.listed && found != nil {
				t.Errorf("found %q, want the cache: %v", found, tc.listed)
			}
			if gone(archive) {
				t.Error("listing removed the cache")
			}
			s.write(t, ".cache/rlock/x", "", 0)
			if err := s.cleanup.Daily(t.Context(), func(line string) { t.Log(line) }); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]bool{wheel: tc.want, archive: tc.want, lock: false, mine: false} {
				if got := gone(path); got != want {
					t.Errorf("%s removed: %v, want %v", path, got, want)
				}
			}
			if !gone(filepath.Join(caches, "uv/.rlock-trash")) {
				t.Error("the trash is still there")
			}
		})
	}
}

func TestCleanupLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		settings      map[string]string
		limit, builds int64
		fails         bool
	}{
		"built in":     {settings: map[string]string{}, limit: 60 << 30, builds: 20 << 30},
		"set":          {settings: map[string]string{"RLOCK_CLEANUP_DISK_GB": "200", "RLOCK_CLEANUP_GO_BUILD_GB": "0.5"}, limit: 200 << 30, builds: 1 << 29},
		"not a number": {settings: map[string]string{"RLOCK_CLEANUP_DISK_GB": "lots"}, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newEngineStand(t, map[string]map[string]string{"*": tc.settings})
			c, _, err := remote.NewCleanup(s.cleanup.Home)
			if tc.fails != (err != nil) {
				t.Fatalf("err = %v, want one: %t", err, tc.fails)
			}
			if err == nil && (c.Limit != tc.limit || c.Builds != tc.builds) {
				t.Errorf("limits = %d and %d, want %d and %d", c.Limit, c.Builds, tc.limit, tc.builds)
			}
		})
	}
}
