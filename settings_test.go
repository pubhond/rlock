package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func readSettingsPage(t *testing.T) string {
	t.Helper()
	page, err := os.ReadFile(filepath.Join("docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(page)
}

func jsonNames(t *testing.T, file, structName string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	ast.Inspect(parsed, func(n ast.Node) bool {
		spec, ok := n.(*ast.TypeSpec)
		if !ok || spec.Name.Name != structName {
			return true
		}
		for _, field := range spec.Type.(*ast.StructType).Fields.List {
			if field.Tag == nil {
				continue
			}
			tag, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				t.Fatal(err)
			}
			name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
			names = append(names, name)
		}
		return false
	})
	if len(names) == 0 {
		t.Fatalf("no settings in %s of %s", structName, file)
	}
	return names
}

func TestEverySettingIsDescribed(t *testing.T) {
	t.Parallel()
	page := readSettingsPage(t)
	tests := map[string]struct {
		heading, file string
		structs       []string
	}{
		"config.json":    {"config.json and .rlock.json", "match/match.go", []string{"Config", "Features", "FastLaneLimits", "DrawPatterns"}},
		"targets":        {"config.json and .rlock.json", "match/targets.go", []string{"Target"}},
		"paths":          {"config.json and .rlock.json", "match/paths.go", []string{"Paths", "DataPath"}},
		"remote.json":    {"remote.json", "remote/client.go", []string{"Config", "Project", "Rule"}},
		"ec2-adhoc.json": {"ec2-adhoc.json", "ec2/adhoc.go", []string{"Settings"}},
		"ec2.json":       {"ec2.json", "ec2/client.go", []string{"Config"}},
		"ad hoc worker":  {"ec2.json", "ec2/adhoc.go", []string{"Adhoc"}},
		"runpod.json":    {"runpod.json", "ec2/runpod.go", []string{"podSettings"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, section, found := strings.Cut(page, "\n## "+tc.heading+"\n")
			if !found {
				t.Fatalf("no heading %q", tc.heading)
			}
			section, _, _ = strings.Cut(section, "\n## ")
			for _, structName := range tc.structs {
				for _, setting := range jsonNames(t, tc.file, structName) {
					described := regexp.MustCompile("\\*\\*`(?:[a-z_.<>]+\\.)?" + setting + "`\\*\\*")
					if !described.MatchString(section) {
						t.Errorf("%s of %s in %s is not described under %q in docs/configuration.md", setting, structName, tc.file, tc.heading)
					}
				}
			}
		})
	}
}

func TestEveryVariableIsDescribed(t *testing.T) {
	t.Parallel()
	page := readSettingsPage(t)
	signals := map[string]bool{
		"RLOCK_HOST": true, "RLOCK_FAILED": true, "RLOCK_READY": true, "RLOCK_ATTACH": true, "RLOCK_NOTE": true, "RLOCK_WORKER_PY": true, "RLOCK_WRAPPER": true,
	}
	names := regexp.MustCompile(`\bRLOCK_[A-Z0-9_]*[A-Z0-9]\b|Getenv\("[A-Z_]+"\)`)
	missing := map[string]string{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == ".claude" || name == "testdata" || name == "__pycache__" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(path)
		script := strings.HasPrefix(path, "provisioning") && (ext == ".py" || ext == "")
		if ext != ".go" && !script || strings.HasSuffix(path, "_test.go") || strings.HasPrefix(d.Name(), "test") {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, name := range names.FindAllString(string(text), -1) {
			name = strings.TrimSuffix(strings.TrimPrefix(name, `Getenv("`), `")`)
			if !signals[name] && !strings.Contains(page, name) {
				missing[name] = path
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range missing {
		t.Errorf("%s in %s is not described in docs/configuration.md", name, path)
	}
}
