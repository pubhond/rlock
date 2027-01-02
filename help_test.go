package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func helpEnv(t *testing.T, files map[string]string) (home string, env []string) {
	t.Helper()
	home = t.TempDir()
	for name, content := range files {
		writeConfig(t, home, name, content)
	}
	return home, []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
}

func ask(t *testing.T, bin, home string, env []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	var out, errs bytes.Buffer
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = env, home, &out, &errs
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return out.String(), errs.String(), cmd.ProcessState.ExitCode()
}

func TestHelpOfEachCommand(t *testing.T) {
	t.Parallel()
	bin := buildRLock(t)
	commands := map[string]struct {
		flags []string
		asks  []string
	}{
		"run":             {flags: []string{"alone", "cache-mounts", "cores", "detach", "engine", "env", "gpu", "image", "inputs", "memory-mb", "must-finish", "needs", "parts", "resource", "shm-size", "tag", "target", "timeout", "wait", "worker"}},
		"status":          {flags: []string{"json", "pc"}},
		"history":         {flags: []string{"json", "n"}},
		"draw":            {flags: []string{"o"}},
		"logs":            {},
		"dashboard":       {flags: []string{"addr"}},
		"targets":         {flags: []string{"json"}},
		"job":             {asks: []string{"help"}},
		"job status":      {flags: []string{"json"}},
		"job logs":        {flags: []string{"collapse", "json", "max-bytes", "offset", "stream", "tail"}},
		"job cancel":      {flags: []string{"force", "grace", "json"}},
		"job collect":     {flags: []string{"clean", "json"}},
		"job edit":        {flags: []string{"json", "timeout", "wait"}},
		"job list":        {flags: []string{"json", "limit", "local", "no-batches", "status"}},
		"ec2":             {asks: []string{"help"}},
		"ec2 up":          {flags: []string{"hours"}},
		"ec2 down":        {flags: []string{"force"}},
		"runpod":          {asks: []string{"help"}},
		"gpu":             {flags: []string{"json", "pc"}, asks: []string{"help"}},
		"images":          {flags: []string{"json", "pc"}},
		"download":        {flags: []string{"about", "dataset", "licence", "list", "parallel", "pc", "rate", "sha256", "to"}},
		"datasets":        {flags: []string{"json", "pc"}},
		"paths":           {flags: []string{"json", "pc"}},
		"catalog":         {asks: []string{"help"}},
		"catalog request": {flags: []string{"about", "host", "json", "kind", "licence", "name", "provider", "sha256", "unpack"}},
		"catalog status":  {flags: []string{"host", "json"}},
		"catalog cancel":  {flags: []string{"host", "json"}},
		"catalog retry":   {flags: []string{"host", "json"}},
		"catalog approve": {flags: []string{"host", "json"}},
		"catalog list":    {flags: []string{"dir", "json"}},
		"catalog add":     {flags: []string{"about", "dir", "kind", "licence", "name", "provider", "sha256"}},
		"catalog sync":    {flags: []string{"dir", "parallel", "pc", "rate"}},
		"catalog rm":      {flags: []string{"dir", "files"}},
		"catalog worker":  {flags: []string{"until-idle"}},
		"mcp":             {},
		"service":         {flags: []string{"addr"}, asks: []string{"help"}},
		"init":            {flags: []string{"f"}},
		"cleanup":         {flags: []string{"apply", "daily"}},
		"temperature":     {},
		"hook":            {},
	}
	files := map[string]string{
		"config.json": `{"jobs":2,"features":{"downloads":true,"datasets":true,"containers":true,"gpu":true,"detach":true,"catalog":true}}`,
		"remote.json": `{"host":"box","projects":{}}`, "ec2-adhoc.json": `{}`, "ec2.json": `{}`, "runpod.json": `{}`, "worker.json": `{"*":{}}`,
	}
	for name, tc := range commands {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home, env := helpEnv(t, files)
			words := strings.Fields(name)
			want, errs, code := ask(t, bin, home, env, append([]string{"help"}, words...)...)
			if code != 0 || errs != "" || !strings.HasPrefix(want, "rlock "+name+": ") {
				t.Fatalf("rlock help %s = %d, stderr %q:\n%s", name, code, errs, want)
			}
			for _, heading := range []string{"\nUsage:\n  rlock " + words[0], "\nExamples:\n  rlock " + words[0]} {
				if !strings.Contains(want, heading) {
					t.Errorf("no %q in:\n%s", heading, want)
				}
			}
			var described []string
			for _, m := range regexp.MustCompile(`(?m)^  -([a-z0-9-]+)(?: [a-zA-Z=,]+)?  +\S`).FindAllStringSubmatch(want, -1) {
				described = append(described, m[1])
			}
			if got := strings.Join(described, " "); got != strings.Join(tc.flags, " ") {
				t.Errorf("flags = %q, want %q in:\n%s", got, tc.flags, want)
			}
			for _, flag := range append(tc.asks, "-h", "--help", "-help") {
				got, errs, code := ask(t, bin, home, env, append(words, flag)...)
				if code != 0 || errs != "" || got != want {
					t.Errorf("rlock %s %s = %d, stderr %q, want the same as rlock help %s:\n%s", name, flag, code, errs, name, got)
				}
			}
			if _, err := os.Stat(filepath.Join(home, ".local")); err == nil {
				t.Error("help left files in the state folder")
			}
		})
	}
}

func TestGeneralHelp(t *testing.T) {
	t.Parallel()
	bin := buildRLock(t)
	home, env := helpEnv(t, nil)
	want, errs, code := ask(t, bin, home, env, "help")
	if code != 0 || errs != "" || !strings.Contains(want, "rlock run ") || !strings.Contains(want, "rlock help all") {
		t.Fatalf("rlock help = %d, stderr %q:\n%s", code, errs, want)
	}
	for _, flag := range []string{"-h", "--help", "-help"} {
		if got, errs, code := ask(t, bin, home, env, flag); code != 0 || errs != "" || got != want {
			t.Errorf("rlock %s = %d, stderr %q:\n%s", flag, code, errs, got)
		}
	}
	if out, errs, code := ask(t, bin, home, env); code != exitUsage || out != "" || errs != want {
		t.Errorf("rlock without a command = %d, stdout %q, stderr:\n%s", code, out, errs)
	}
}

func TestHelpNamesOnlyWhatIsSetUp(t *testing.T) {
	t.Parallel()
	bin := buildRLock(t)
	tests := map[string]struct {
		files       map[string]string
		args        []string
		want, never []string
	}{
		"run, nothing set up": {
			args:  []string{"run", "-h"},
			want:  []string{"-wait", "-resource", "-timeout", "-env", "not set up on this machine", "rlock help all"},
			never: []string{"-image", "-gpu", "-detach", "-target", "-parts", "-alone", "-needs"},
		},
		"run with a second computer": {
			files: map[string]string{"remote.json": `{"host":"box","projects":{}}`},
			args:  []string{"run", "-h"},
			want:  []string{"-target", "pc"},
			never: []string{"-parts", "ec2", "runpod", "-gpu"},
		},
		"run with an EC2 worker": {
			files: map[string]string{"ec2.json": `{}`},
			args:  []string{"run", "-h"},
			want:  []string{"-target", "ec2", "-parts", "-detach", "here"},
			never: []string{"runpod", "-gpu", "-image"},
		},
		"status without a second computer": {
			args: []string{"status", "-h"}, want: []string{"-json"}, never: []string{"-pc"},
		},
		"everything": {
			args: []string{"help", "all"},
			want: []string{"rlock ec2 up", "rlock runpod", "rlock mcp", "-image", "-gpu", "-parts", "remote.json", "runpod.json", "ec2-adhoc.json", "worker.json", `"features": {"containers": true}`},
		},
		"a command that is not set up": {
			args: []string{"help", "runpod"}, want: []string{"Not set up on this machine", "runpod.json"},
		},
		"part of the catalog, not set up": {
			args: []string{"catalog", "add", "-h"}, want: []string{"Not set up on this machine", `"catalog": true`, "-licence"},
		},
		"the settings": {
			args: []string{"help", "config"}, want: []string{"config.json", "remote.json", "worker.json", "RLOCK_CONFIG"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home, env := helpEnv(t, tc.files)
			out, errs, code := ask(t, bin, home, env, tc.args...)
			if code != 0 || errs != "" {
				t.Fatalf("rlock %v = %d, stderr %q", tc.args, code, errs)
			}
			for _, s := range tc.want {
				if !strings.Contains(out, s) {
					t.Errorf("no %q in:\n%s", s, out)
				}
			}
			for _, s := range tc.never {
				if strings.Contains(out, s) {
					t.Errorf("%q in:\n%s", s, out)
				}
			}
		})
	}
}

func TestWrongUsage(t *testing.T) {
	t.Parallel()
	bin := buildRLock(t)
	home, env := helpEnv(t, nil)
	tests := map[string]struct {
		args []string
		want []string
	}{
		"unknown command":            {args: []string{"stauts"}, want: []string{`unknown command "stauts"`, "rlock status"}},
		"unknown flag":               {args: []string{"run", "-x", "--", "true"}, want: []string{"-x", "rlock run -h"}},
		"nothing to run":             {args: []string{"run"}, want: []string{"rlock run -h"}},
		"history, unknown flag":      {args: []string{"history", "-lines", "3"}, want: []string{"-lines", "rlock history -h"}},
		"cleanup, a word too many":   {args: []string{"cleanup", "all"}, want: []string{`"all"`, "rlock cleanup -h"}},
		"targets, a word too many":   {args: []string{"targets", "all"}, want: []string{`"all"`, "rlock targets -h"}},
		"draw, a word too many":      {args: []string{"draw", "x"}, want: []string{`"x"`, "rlock draw -h"}},
		"dashboard, a word too many": {args: []string{"dashboard", "x"}, want: []string{`"x"`, "rlock dashboard -h"}},
		"logs of no number":          {args: []string{"logs", "x"}, want: []string{`"x"`, "rlock logs -h"}},
		"service without a word":     {args: []string{"service"}, want: []string{"rlock service -h"}},
		"service, unknown word":      {args: []string{"service", "start"}, want: []string{`"start"`, "rlock service -h"}},
		"gpu without a word":         {args: []string{"gpu"}, want: []string{"rlock gpu -h"}},
		"mcp, a word too many":       {args: []string{"mcp", "x"}, want: []string{`"x"`, "rlock mcp -h"}},
		"job without a word":         {args: []string{"job"}, want: []string{"rlock job -h"}},
		"job, unknown word":          {args: []string{"job", "stop"}, want: []string{`"stop"`, "rlock job -h"}},
		"job logs, unknown flag":     {args: []string{"job", "logs", "-lines", "3"}, want: []string{"-lines", "rlock job logs -h"}},
		"catalog without a word":     {args: []string{"catalog"}, want: []string{"rlock catalog -h"}},
		"help for nothing known":     {args: []string{"help", "stauts"}, want: []string{`"stauts"`, "rlock help"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, errs, code := ask(t, bin, home, env, tc.args...)
			if code != exitUsage || out != "" {
				t.Errorf("rlock %v = %d, stdout %q, want %d", tc.args, code, out, exitUsage)
			}
			for _, s := range tc.want {
				if !strings.Contains(errs, s) {
					t.Errorf("no %q in:\n%s", s, errs)
				}
			}
		})
	}
}

func TestHelpFlagOfAWrappedCommand(t *testing.T) {
	t.Parallel()
	bin := buildRLock(t)
	tests := map[string]struct{ args []string }{
		"after --":   {args: []string{"run", "--", "printf", "%s", "--help"}},
		"without --": {args: []string{"run", "printf", "%s", "--help"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home, env := helpEnv(t, nil)
			if out, _, code := ask(t, bin, home, env, tc.args...); code != 0 || out != "--help" {
				t.Errorf("rlock %v = %d %q, want the output of printf", tc.args, code, out)
			}
		})
	}
}
