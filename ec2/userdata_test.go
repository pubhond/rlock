package ec2_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/ec2"
)

func TestUserData(t *testing.T) {
	t.Parallel()
	key := "ssh-ed25519 " + strings.Repeat("A", 68)
	until := time.Unix(1798750800, 0)
	for name, tc := range map[string]struct {
		key   string
		fresh bool
		want  string
	}{
		"new disk":      {key: key, fresh: true, want: "[[ yes == yes ]]"},
		"from snapshot": {key: key + " me@here", want: "[[ no == yes ]]"},
		"other key":     {key: "ssh-rsa AAAA"},
		"injection":     {key: "ssh-ed25519 AAAA'$(id)"},
		"no key":        {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data, err := ec2.UserData(ec2.BootOptions{Key: tc.key, Fresh: tc.fresh, Slots: 24, Until: until})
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
			r, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			script := string(raw)
			if left := regexp.MustCompile(`@[A-Z]+@`).FindAllString(script, -1); left != nil {
				t.Errorf("not filled in: %v", left)
			}
			timer := "left=$(( (1798750800 - $(date +%s)) / 60 ))\nexec shutdown -h \"+$(( left > 0 ? left : 0 ))\"\n"
			for _, want := range []string{tc.want, "rlock-worker serve 24 2400\n", "restrict " + key + "'", timer, "systemctl enable --now rlock-limit\n", "copier==", "go/pkg/mod .docker-data .rlock-tools;", "PATH=/home/rlock/.rlock-tools/bin:"} {
				if !strings.Contains(script, want) {
					t.Errorf("script lacks %q", want)
				}
			}
			if strings.LastIndex(script, "shutdown -c") > strings.Index(script, timer) || strings.LastIndex(script, "shutdown -h") != strings.Index(script, timer)+strings.Index(timer, "shutdown -h") {
				t.Error("the end of the worker is not its last timer")
			}
			if left := regexp.MustCompile(`(?m)^[ \t]*# .*`).FindString(script); left != "" {
				t.Errorf("a comment takes up room: %q", left)
			}
			if !strings.HasPrefix(script, "#!/bin/bash\n") || !strings.Contains(script, "#!/usr/bin/python3\n") {
				t.Error("a first line that names an interpreter is gone")
			}
			if strings.Contains(script, "fstrim") {
				t.Error("disks made by run-instances cannot be trimmed")
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-n")
			cmd.Stdin = strings.NewReader(script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("bash -n: %v: %s", err, out)
			}
		})
	}
}
