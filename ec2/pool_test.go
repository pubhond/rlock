package ec2_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
)

func TestPoolBoundaries(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ worker, account, id string }{
		"path":               {"../bad", "012345678901", "i-bbbbbbbb"},
		"primary name":       {"a", "012345678901", "i-bbbbbbbb"},
		"another account":    {"b", "112345678901", "i-bbbbbbbb"},
		"duplicate instance": {"b", "012345678901", "i-aaaaaaaa"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			b := filepath.Join(root, "ec2", "workers", "b")
			if err := os.MkdirAll(b, 0700); err != nil {
				t.Fatal(err)
			}
			for path, data := range map[string]string{
				filepath.Join(root, "ec2.json"):         `{"account":"012345678901","region":"us-east-1","profile":"test","hourly_usd":1,"instance":"i-aaaaaaaa"}`,
				filepath.Join(root, "ec2", "pool.json"): `{"workers":["` + tc.worker + `"]}`,
				filepath.Join(b, "ec2.json"):            `{"account":"` + tc.account + `","region":"us-east-1","profile":"test","hourly_usd":1,"instance":"` + tc.id + `"}`,
			} {
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			c, err := ec2.Load(filepath.Join(root, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			code, err := c.Command(t.Context(), []string{"stop", "missing"})
			if code != 125 || err == nil {
				t.Fatalf("bad pool accepted: %d, %v", code, err)
			}
		})
	}
}

func TestPoolDispatch(t *testing.T) {
	root := t.TempDir()
	repo := t.TempDir()
	if err := exec.CommandContext(t.Context(), "git", "init", "-q", repo).Run(); err != nil {
		t.Fatal(err)
	}
	b := filepath.Join(root, "ec2", "workers", "b")
	if err := os.MkdirAll(filepath.Join(b, "ec2"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOCK_POOL", root)
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, body := range map[string]string{
		"ec2.json":                 `{"account":"012345678901","region":"us-east-1","profile":"test","hourly_usd":1,"instance":"i-aaaaaaaa","projects":["` + repo + `"]}`,
		"ec2/pool.json":            `{"workers":["b"]}`,
		"ec2/workers/b/ec2.json":   `{"account":"012345678901","region":"us-east-1","profile":"test","hourly_usd":2,"instance":"i-bbbbbbbb","projects":["` + repo + `"]}`,
		"ec2/workers/b/ec2/worker": "", "ec2/workers/b/ec2/i-bbbbbbbb.hosts": "",
		"aws": `#!/bin/sh
case "$*" in
 *get-caller-identity*) echo '{"Account":"012345678901"}';;
 *start-instances*) touch "$MOCK_POOL/started";;
 *describe-instances*)
    state=running
    case "$*" in
      *i-aaaaaaaa*) id=i-aaaaaaaa ;;
      *) id=i-bbbbbbbb; if test -e "$MOCK_POOL/cold" && ! test -e "$MOCK_POOL/started"; then state=stopped; fi ;;
    esac
    printf '{"InstanceId":"%s","State":{"Name":"%s"},"InstanceLifecycle":"spot","PublicIpAddress":"192.0.2.1"}\n' "$id" "$state";;
 *) exit 1;;
esac
`,
		"ssh": `#!/bin/sh
case "$*" in *i-aaaaaaaa*) node=a ;; *) node=b ;; esac
case "$*" in
 *'python3 -') cat >/dev/null; cat "$MOCK_POOL/$node.status" ;;
 *'rlock-worker submit'*) cat > "$MOCK_POOL/$node.job";;
 *'rlock-worker begin'*|*'rlock-worker status'*) exit 0;;
 *) exit 1;;
esac
`,
		"rsync": "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	config, err := ec2.Load(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		a, b  ec2.Status
		pin   string
		args  []string
		parts string
		want  map[string][]string
		cold  bool
	}{
		"fills two workers": {
			a: ec2.Status{Cores: 4, Slots: 2, Memory: 10000}, b: ec2.Status{Cores: 4, Slots: 2, Memory: 10000},
			parts: "one,two,three,four", want: map[string][]string{"a": {"one", "three"}, "b": {"two", "four"}},
		},
		"memory bound": {
			a: ec2.Status{Cores: 32, Slots: 24, Memory: 60000, ReservedMB: 55000}, b: ec2.Status{Cores: 4, Slots: 2, Memory: 10000},
			parts: "one", want: map[string][]string{"b": {"one"}},
		},
		"host ports": {
			a: ec2.Status{Cores: 32, Slots: 24, Memory: 60000, Jobs: []ec2.JobStatus{{Started: 1, Resource: "host-ports"}}}, b: ec2.Status{Cores: 16, Slots: 12, Memory: 32000},
			parts: "one", args: []string{"npx", "playwright", "test"}, want: map[string][]string{"b": {"one"}},
		},
		"manual placement": {
			pin: "b", parts: "one", want: map[string][]string{"b": {"one"}},
		},
		"prefer warm capacity": {
			cold: true, a: ec2.Status{Cores: 4, Slots: 2, Memory: 10000}, b: ec2.Status{Cores: 64, Slots: 48, Memory: 126000},
			parts: "one", want: map[string][]string{"a": {"one"}},
		},
		"stopped worker is not woken": {
			cold: true, a: ec2.Status{Cores: 4, Slots: 2, Memory: 10000, Running: 2}, b: ec2.Status{Cores: 64, Slots: 48, Memory: 126000},
			parts: "one,two", want: map[string][]string{"a": {"one", "two"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, file := range []string{"cold", "started", "a.job", "b.job"} {
				if err := os.Remove(filepath.Join(root, file)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			if tc.cold {
				if err := os.WriteFile(filepath.Join(root, "cold"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			for node, s := range map[string]ec2.Status{"a": tc.a, "b": tc.b} {
				s.State = "running"
				s.Hourly = 1
				data, err := json.Marshal(s)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(filepath.Join(root, node+".status"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			st, err := config.Status(t.Context())
			if err != nil || len(st.Workers) != 2 || !tc.cold && st.Cores != tc.a.Cores+tc.b.Cores {
				t.Fatalf("pool status=%+v, %v", st, err)
			}
			if _, err = os.Stat(filepath.Join(root, "started")); !os.IsNotExist(err) {
				t.Fatal("status woke worker")
			}
			code, err := config.Run(t.Context(), repo, append([]string{"run"}, tc.args...), ec2.Options{Worker: tc.pin, Parts: tc.parts, Wait: time.Hour, Detach: true})
			if err != nil || code != 0 {
				t.Fatalf("run: %v %d", err, code)
			}
			got := map[string][]string{}
			for _, node := range []string{"a", "b"} {
				data, err := os.ReadFile(filepath.Join(root, node+".job"))
				if os.IsNotExist(err) {
					continue
				}
				var job ec2.Request
				if err != nil || json.Unmarshal(data, &job) != nil {
					t.Fatalf("bad manifest %s %v", data, err)
				}
				if job.Movable != (tc.pin == "" && strings.Contains(tc.parts, ",")) {
					t.Errorf("unexpected move eligibility for %s: %t", node, job.Movable)
				}
				got[node] = job.Parts
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			if _, err = os.Stat(filepath.Join(root, "started")); !os.IsNotExist(err) {
				t.Error("sending a job started a stopped worker")
			}
		})
	}
}
