package ec2_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
)

const adhocWorker = `{"account":"012345678901","region":"us-east-1","profile":"test","hourly_usd":1,"instance":"i-aaaaaaaa","projects":["REPO"],"adhoc":{"launched":"2026-12-31T08:00:00Z","until":"2099-12-31T14:00:00Z"}}`

func capture(t *testing.T, stream **os.File, do func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	was := *stream
	*stream = file
	defer func() { *stream = was }()
	do()
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func workerHome(t *testing.T, config string) (dir, repo string, c ec2.Config) {
	t.Helper()
	dir, repo = t.TempDir(), newRepo(t)
	t.Setenv("STUB", dir)
	t.Setenv("RLOCK_DIR", filepath.Join(dir, "state"))
	onPath(t, dir)
	writeFiles(t, dir, map[string]string{
		"ec2.json":   strings.Replace(config, "REPO", repo, 1),
		"ec2/worker": "", "ec2/i-aaaaaaaa.hosts": "",
		"aws": `#!/bin/sh
case "$*" in
 *get-caller-identity*) echo '{"Account":"012345678901"}';;
 *describe-instances*)
   state=running; test -e "$STUB/gone" && state=terminated
   echo '{"InstanceId":"i-aaaaaaaa","State":{"Name":"'$state'"},"InstanceLifecycle":"spot","PublicIpAddress":"192.0.2.1"}';;
 *) exit 1;;
esac
`,
		"ssh": `#!/bin/sh
case "$*" in
 *'rlock-worker submit'*) cat >/dev/null;;
 *'rlock-worker follow'*) test -e "$STUB/dies" && { touch "$STUB/gone"; exit 255; }; exit 0;;
 *done.json*) echo '{"code":7}';;
esac
`,
		"rsync": "#!/bin/sh\nexit 0\n",
	})
	c, err := ec2.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, repo, c
}

func TestResultsStayOutOfTheCheckout(t *testing.T) {
	dir, repo, c := workerHome(t, adhocWorker)
	code, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour})
	if err != nil || code != 7 {
		t.Fatalf("run = %d, %v", code, err)
	}
	records := ec2.Records(filepath.Join(dir, "config.json"))
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	want := filepath.Join(ec2.ResultsDir(), records[0].ID)
	if records[0].Dir() != want || !strings.HasPrefix(want, filepath.Join(dir, "state", "ec2-results")) {
		t.Errorf("results in %q, want %q", records[0].Dir(), want)
	}
	if code, _, ok := records[0].Collected(); !ok || code != 7 {
		t.Errorf("collected = %d, %v", code, ok)
	}
	if _, err := os.Stat(filepath.Join(repo, ".rlock-artifacts")); !os.IsNotExist(err) {
		t.Errorf("the checkout has results: %v", err)
	}
}

func TestBatchResultsKeepAgentFilesApart(t *testing.T) {
	dir, repo, c := workerHome(t, adhocWorker)
	writeFiles(t, dir, map[string]string{"rsync": `#!/bin/sh
for to; do :; done
case "$to" in rlock@*) exit 0;; esac
mkdir -p "$to/main/files/site" "$to/main/other" "$to/.claude"
for name in run.log files/CLAUDE.md files/site/app.js other/x; do echo x > "$to/main/$name"; done
echo x > "$to/.claude/settings.json"; echo '{"code":0}' > "$to/done.json"
`})
	if code, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour}); err != nil || code != 7 {
		t.Fatalf("run = %d, %v", code, err)
	}
	records := ec2.Records(filepath.Join(dir, "config.json"))
	if len(records) != 1 {
		t.Fatalf("records = %+v", records)
	}
	if got := heldNames(t, records[0].Dir()); !slices.Equal(got, []string{"done.json", "main/files/CLAUDE.md.held", "main/files/site/app.js", "main/run.log"}) {
		t.Errorf("results = %q", got)
	}
}

func TestOldRecordsKeepTheirPlace(t *testing.T) {
	t.Parallel()
	r := ec2.Record{ID: "0123456789abcdef01234567", Root: "/work/app"}
	if want := "/work/app/.rlock-artifacts/0123456789abcdef01234567"; r.Dir() != want {
		t.Errorf("dir = %q, want %q", r.Dir(), want)
	}
}

func TestLostJob(t *testing.T) {
	for name, tc := range map[string]struct {
		config string
		opt    ec2.Options
		lost   bool
		again  string
	}{
		"ad hoc":      {config: adhocWorker, opt: ec2.Options{Cores: 4, Wait: 30 * time.Minute}, lost: true, again: "-target ec2 -cores 4 -- go test './my dir/...'"},
		"all flags":   {config: adhocWorker, opt: ec2.Options{Cores: 4, MemoryMB: 4096, Resource: "db", Parts: "a,b", Wait: 2 * time.Hour}, lost: true, again: "-target ec2 -resource db -cores 4 -memory-mb 4096 -parts a,b -wait 2h0m0s -- go test './my dir/...'"},
		"pool worker": {config: strings.Replace(adhocWorker, `,"adhoc":{"launched":"2026-12-31T08:00:00Z","until":"2099-12-31T14:00:00Z"}`, "", 1), opt: ec2.Options{Wait: time.Hour}},
	} {
		t.Run(name, func(t *testing.T) {
			dir, repo, c := workerHome(t, tc.config)
			writeFiles(t, dir, map[string]string{"dies": ""})
			code, err := c.Run(t.Context(), repo, []string{"go", "test", "./my dir/..."}, tc.opt)
			if code != 125 || err == nil {
				t.Fatalf("run = %d, %v", code, err)
			}
			want := "lost with the EC2 worker. Send it again: cd '" + repo + "' && rlock run " + tc.again
			if got := strings.Contains(err.Error(), want); got != tc.lost {
				t.Errorf("error = %v\nwant %q: %v", err, want, tc.lost)
			}
			records := ec2.Records(filepath.Join(dir, "config.json"))
			if len(records) != 1 || records[0].Lost != tc.lost {
				t.Errorf("records = %+v", records)
			}
		})
	}
}

func TestCollectAgain(t *testing.T) {
	dir, repo, c := workerHome(t, adhocWorker)
	if _, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour}); err != nil {
		t.Fatal(err)
	}
	record := ec2.Records(filepath.Join(dir, "config.json"))[0]
	writeFiles(t, dir, map[string]string{"gone": ""})
	var code int
	var err error
	said := capture(t, &os.Stderr, func() { code, err = c.Command(t.Context(), []string{"collect", record.ID}) })
	if err != nil || code != 7 || !strings.Contains(said, record.Dir()) {
		t.Errorf("collect = %d, %v, %q", code, err, said)
	}
}

func TestSweepResults(t *testing.T) {
	_, repo, c := workerHome(t, adhocWorker)
	for name, tc := range map[string]struct {
		folder string
		days   int
		stays  bool
	}{
		"old":           {folder: "aaaaaaaaaaaaaaaaaaaaaaaa", days: 15},
		"recent":        {folder: "bbbbbbbbbbbbbbbbbbbbbbbb", days: 13, stays: true},
		"somebody else": {folder: "notes", days: 90, stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(ec2.ResultsDir(), tc.folder)
			writeFiles(t, path, map[string]string{"main/run.log": "x"})
			at := time.Now().AddDate(0, 0, -tc.days)
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); (err == nil) != tc.stays {
				t.Errorf("stat = %v, want it to stay: %v", err, tc.stays)
			}
		})
	}
}

func TestDeletedWorker(t *testing.T) {
	dir, repo, c := workerHome(t, adhocWorker)
	writeFiles(t, dir, map[string]string{"gone": "", "ec2/spot.json": "{}"})
	if s, err := c.Status(t.Context()); err != nil || s.State != "terminated" {
		t.Errorf("status = %q, %v", s.State, err)
	}
	if _, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour}); !errors.Is(err, ec2.ErrNoWorker) {
		t.Errorf("run = %v", err)
	}
}

func TestNoBatchIsSentWithAnOldRsync(t *testing.T) {
	dir, repo, c := workerHome(t, adhocWorker)
	writeFiles(t, dir, map[string]string{
		"ssh":   "#!/bin/sh\ntouch \"$STUB/called\"\n",
		"rsync": "#!/bin/sh\necho 'rsync  version 3.2.7  protocol version 31'\n",
	})
	if code, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour}); code != 2 || err == nil || !strings.Contains(err.Error(), "rsync") {
		t.Errorf("run = %d, %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "called")); !os.IsNotExist(err) {
		t.Errorf("the worker was asked: %v", err)
	}
}

func TestBatchNamesAreOneSafeLine(t *testing.T) {
	dir, repo, c := workerHome(t, adhocWorker)
	if _, err := c.Run(t.Context(), repo, []string{"true"}, ec2.Options{Wait: time.Hour, Project: "a\nb\x1b[2J", Worktree: "c\rd"}); err != nil {
		t.Fatal(err)
	}
	records := ec2.Records(filepath.Join(dir, "config.json"))
	if len(records) != 1 || records[0].Project != "a b[2J" || records[0].Worktree != "c d" {
		t.Errorf("records = %+v", records)
	}
}
