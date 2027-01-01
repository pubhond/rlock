package service

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const Label = "dev.rlock.dashboard"

type Config struct {
	Binary string
	Addr   string
	LogDir string
	Env    map[string]string
}

type Status struct {
	Installed bool
	Running   bool
	PID       string
	Plist     string
}

var (
	pidLine   = regexp.MustCompile(`(?m)^\s*pid = (\d+)`)
	stateLine = regexp.MustCompile(`(?m)^\s*state = (\w+)`)
)

func PlistPath() (string, error) { return plistPath(Label) }

func plistPath(label string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), nil
}

type Job struct {
	Label    string
	Args     []string
	Interval time.Duration
	Log      string
	Env      map[string]string
}

func Plist(c Config) []byte {
	return plist(Job{Label: Label, Args: []string{c.Binary, "dashboard", "-addr", c.Addr}, Log: filepath.Join(c.LogDir, "dashboard.log"), Env: c.Env})
}

func JobPlist(j Job) []byte { return plist(j) }

func plist(j Job) []byte {
	var b bytes.Buffer
	tag := func(indent, name, text string) {
		b.WriteString(indent + "<" + name + ">")
		xml.EscapeText(&b, []byte(text))
		b.WriteString("</" + name + ">\n")
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	tag("\t", "key", "Label")
	tag("\t", "string", j.Label)
	tag("\t", "key", "ProgramArguments")
	b.WriteString("\t<array>\n")
	for _, arg := range j.Args {
		tag("\t\t", "string", arg)
	}
	b.WriteString("\t</array>\n")
	tag("\t", "key", "RunAtLoad")
	b.WriteString("\t<true/>\n")
	if j.Interval > 0 {
		tag("\t", "key", "StartInterval")
		tag("\t", "integer", strconv.Itoa(int(j.Interval.Seconds())))
	} else {
		tag("\t", "key", "KeepAlive")
		b.WriteString("\t<true/>\n")
		tag("\t", "key", "ThrottleInterval")
		tag("\t", "integer", "10")
	}
	tag("\t", "key", "StandardOutPath")
	tag("\t", "string", j.Log)
	tag("\t", "key", "StandardErrorPath")
	tag("\t", "string", j.Log)
	if len(j.Env) > 0 {
		tag("\t", "key", "EnvironmentVariables")
		b.WriteString("\t<dict>\n")
		for _, k := range slices.Sorted(maps.Keys(j.Env)) {
			tag("\t\t", "key", k)
			tag("\t\t", "string", j.Env[k])
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func InstallJob(j Job) error {
	if err := supported(); err != nil {
		return err
	}
	path, err := plistPath(j.Label)
	if err != nil {
		return err
	}
	return load(path, j.Label, filepath.Dir(j.Log), plist(j))
}

func RemoveJob(label string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	path, err := plistPath(label)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	stop(label)
	return nil
}

func load(path, label, logDir string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		return err
	}
	stop(label)
	if out, err := launchctl("bootstrap", domain(), path); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(out))
	}
	return nil
}

func Install(c Config) (string, error) {
	if err := supported(); err != nil {
		return "", err
	}
	path, err := PlistPath()
	if err != nil {
		return "", err
	}
	return path, load(path, Label, c.LogDir, Plist(c))
}

func Uninstall() error {
	if err := supported(); err != nil {
		return err
	}
	path, err := PlistPath()
	if err != nil {
		return err
	}
	stop(Label)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func Current() (Status, error) {
	if err := supported(); err != nil {
		return Status{}, err
	}
	path, err := PlistPath()
	if err != nil {
		return Status{}, err
	}
	s := Status{Plist: path}
	if _, err := os.Stat(path); err == nil {
		s.Installed = true
	}
	out, err := launchctl("print", target())
	if err != nil {
		return s, nil
	}
	if m := stateLine.FindStringSubmatch(out); m != nil {
		s.Running = m[1] == "running"
	}
	if m := pidLine.FindStringSubmatch(out); m != nil {
		s.PID = m[1]
	}
	return s, nil
}

func stop(label string) {
	if _, err := launchctl("bootout", domain()+"/"+label); err != nil {
		return
	}
	for range 50 {
		if _, err := launchctl("print", domain()+"/"+label); err != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func supported() error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("this uses launchd and only works on macOS; run `rlock dashboard` under your own service manager instead")
	}
	return nil
}

func domain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

func target() string {
	return domain() + "/" + Label
}

func launchctl(args ...string) (string, error) {
	out, err := exec.Command("launchctl", args...).CombinedOutput()
	return string(out), err
}
