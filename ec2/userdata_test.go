package ec2_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
	"math/rand/v2"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
	ec2scripts "github.com/pubhond/rlock/provisioning/ec2"
)

func TestUserData(t *testing.T) {
	t.Parallel()
	random := make([]byte, 51)
	rand.NewChaCha8([32]byte{}).Read(random)
	key := "ssh-ed25519 " + base64.StdEncoding.EncodeToString(random)
	until := time.Unix(1798750800, 0)
	for name, tc := range map[string]struct {
		key   string
		arch  string
		fresh bool
		sums  [2]string
		want  string
	}{
		"new disk":      {key: key, arch: "x86_64", fresh: true, want: "[[ yes == yes ]]", sums: [2]string{"buildx=9030", "buildx=05c8"}},
		"from snapshot": {key: key + " me@here", arch: "x86_64", want: "[[ no == yes ]]", sums: [2]string{"trivyarch=64bit", "trivyarch=ARM64"}},
		"other key":     {key: "ssh-rsa AAAA", arch: "x86_64"},
		"injection":     {key: "ssh-ed25519 AAAA'$(id)", arch: "x86_64"},
		"no key":        {arch: "x86_64"},
		"ARM":           {key: key, arch: "arm64", fresh: true, want: "[[ yes == yes ]]", sums: [2]string{"buildx=05c8", "buildx=9030"}},
		"no such type":  {key: key, arch: "mips"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data, err := ec2.UserData(ec2.BootOptions{Key: tc.key, Arch: tc.arch, Fresh: tc.fresh, Slots: 24, Until: until})
			if tc.want == "" {
				if err == nil {
					t.Error("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(data) > 16384 {
				t.Errorf("%d bytes are too many for EC2", len(data))
			}
			t.Logf("%d of 16384 bytes", len(data))
			r, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			script := string(raw)
			if !strings.Contains(script, tc.sums[0]) || strings.Contains(script, tc.sums[1]) {
				t.Errorf("the checksums are not those of %s only", tc.arch)
			}
			if left := regexp.MustCompile(`@[A-Z]+@`).FindAllString(script, -1); left != nil {
				t.Errorf("not filled in: %v", left)
			}
			timer := "left=$(( (1798750800 - $(date +%s)) / 60 ))\nexec shutdown -h \"+$(( left > 0 ? left : 0 ))\"\n"
			for _, want := range []string{tc.want, "rlock-worker serve 24 2400\n", "restrict " + key + "'", timer, "systemctl enable --now rlock-limit\n", "copier-", "--exclude-newer", "--ignore-scripts", "go/pkg/mod .docker-data;", "\ntools=/usr/local/lib/rlock-tools.sh\nbash $tools || bash $tools ||", "Environment=PATH=/usr/local/bin:/usr/bin:/bin:$(pg_config --bindir):/home/rlock/go/bin\n"} {
				if !strings.Contains(script, want) {
					t.Errorf("script lacks %q", want)
				}
			}
			for _, gone := range []string{".rlock-tools", "latest-v", "SHASUMS", "mode=json"} {
				if strings.Contains(script, gone) {
					t.Errorf("script has %q", gone)
				}
			}
			if strings.LastIndex(script, "shutdown -c") > strings.Index(script, timer) || strings.LastIndex(script, "shutdown -h") != strings.Index(script, timer)+strings.Index(timer, "shutdown -h") {
				t.Error("the end of the worker is not its last timer")
			}
			if !strings.HasPrefix(script, "#!/bin/bash\n") || !strings.Contains(script, "#!/usr/bin/python3\n") {
				t.Error("a first line that names an interpreter is gone")
			}
			if strings.Contains(script, "fstrim") {
				t.Error("disks made by run-instances cannot be trimmed")
			}
			if left := regexp.MustCompile(`(?m)^[ \t]*# .*`).FindAllString(script, -1); left != nil {
				t.Errorf("%d comment lines take room", len(left))
			}
			_, worker, _ := strings.Cut(script, "cat >/usr/local/bin/rlock-worker <<'EOF'\n")
			worker, _, _ = strings.Cut(worker, "\nEOF\n")
			same := exec.CommandContext(t.Context(), "python3", "-I", "-c", "import ast,sys\nsent,kept=sys.stdin.read().split(chr(0))\nsame=lambda s:ast.dump(ast.parse(s)).replace(chr(92)+\"t\",\" \"*4)\nassert same(sent)==same(kept)")
			same.Stdin = strings.NewReader(worker + "\x00" + ec2scripts.Worker)
			if out, err := same.CombinedOutput(); err != nil {
				t.Errorf("the worker changed on its way: %v: %s", err, out)
			}
			for _, got := range regexp.MustCompile(`(?m)^curl .* -o "?([^"\n]+)"?\n(.*)`).FindAllStringSubmatch(script, -1) {
				if !strings.HasPrefix(got[2], "echo \"$") || !strings.HasSuffix(got[2], "sum  "+got[1]+"\" | sha256sum -c -") {
					t.Errorf("%s is used without a check: %s", got[1], got[2])
				}
			}
			if kept := regexp.MustCompile(`(?m)^tar -x[a-np-zJ]*f .* -C /.*`).FindAllString(script, -1); kept != nil {
				t.Errorf("the owner in the archive can be the account of the jobs: %q", kept)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-n")
			cmd.Stdin = strings.NewReader(script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("bash -n: %v: %s", err, out)
			}
		})
	}
}
