package remote

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestConfigHosts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		json      string
		host      string
		hosts     []string
		fails     bool
		stricterr bool
	}{
		"single host":           {json: `{"host":"pc","projects":{}}`, host: "pc", hosts: []string{"pc"}},
		"single host list":      {json: `{"host":"pc","hosts":[],"projects":{}}`, host: "pc", hosts: []string{"pc"}},
		"hosts only":            {json: `{"hosts":["pc","laptop"],"projects":{}}`, host: "pc", hosts: []string{"pc", "laptop"}},
		"default host in list":  {json: `{"host":"laptop","hosts":["pc","laptop"],"projects":{}}`, host: "laptop", hosts: []string{"pc", "laptop"}},
		"default host appended": {json: `{"host":"gpu","hosts":["pc","laptop"],"projects":{}}`, host: "gpu", hosts: []string{"gpu", "pc", "laptop"}},
		"duplicates removed":    {json: `{"hosts":["pc","pc","laptop"],"projects":{}}`, host: "pc", hosts: []string{"pc", "laptop"}},
		"no host":               {json: `{"projects":{}}`, fails: true},
		"bad default host":      {json: `{"host":"-proxy","projects":{}}`, fails: true},
		"bad host in list":      {json: `{"hosts":["pc","-proxy"],"projects":{}}`, fails: true},
		"unknown field strict":  {json: `{"host":"pc","projects":{"repo":{"future":true}}}`, host: "pc", hosts: []string{"pc"}, stricterr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "remote.json")
			if err := os.WriteFile(file, []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := loadConfig(file)
			if tc.stricterr {
				if _, strictErr := readConfig(file); strictErr == nil {
					t.Error("readConfig accepted an unknown field")
				}
			}
			if (err != nil) != tc.fails {
				t.Fatalf("error = %v, want one: %v", err, tc.fails)
			}
			if err != nil {
				return
			}
			if cfg.Host != tc.host || !slices.Equal(cfg.Hosts, tc.hosts) || !slices.Equal(cfg.Targets(), tc.hosts) {
				t.Errorf("host = %q, hosts = %v, targets = %v, want %q and %v", cfg.Host, cfg.Hosts, cfg.Targets(), tc.host, tc.hosts)
			}
			got, err := Hosts(file)
			if err != nil || !slices.Equal(got, tc.hosts) {
				t.Errorf("Hosts(file) = %v, %v, want %v", got, err, tc.hosts)
			}
		})
	}
}

func TestReadLibraryHosts(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *" off "*) exit 255 ;;
  *" laptop "*) echo '{"folder":"/laptop","datasets":[{"name":"lap-set","disk_bytes":3}]}' ;;
  *" pc "*) echo '{"folder":"/pc","datasets":[{"name":"pc-set","disk_bytes":7}]}' ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	config := filepath.Join(home, "remote.json")
	if err := os.WriteFile(config, []byte(`{"host":"pc","hosts":["pc","laptop","off"],"projects":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadLibrary(t.Context(), home, config)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "pc" || got.Folder != "/pc" || len(got.Datasets) != 1 || got.Datasets[0].Name != "pc-set" {
		t.Errorf("default host report = %+v, want pc with pc-set", got)
	}
	if len(got.Hosts) != 3 {
		t.Fatalf("hosts = %+v, want pc, laptop and off", got.Hosts)
	}
	for i, want := range []struct {
		host, folder, dataset string
		fails                 bool
	}{
		{"pc", "/pc", "pc-set", false},
		{"laptop", "/laptop", "lap-set", false},
		{"off", "", "", true},
	} {
		at := got.Hosts[i]
		if at.Host != want.host || at.Folder != want.folder || (at.Error != "") != want.fails {
			t.Errorf("hosts[%d] = %+v, want %+v", i, at, want)
		}
		if want.dataset != "" && (len(at.Datasets) != 1 || at.Datasets[0].Name != want.dataset) {
			t.Errorf("hosts[%d] datasets = %+v, want %s", i, at.Datasets, want.dataset)
		}
	}
	if err := os.WriteFile(config, []byte(`{"host":"off","projects":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = ReadLibrary(t.Context(), home, config)
	if err == nil || got.Host != "off" || len(got.Hosts) != 1 || got.Hosts[0].Error == "" {
		t.Errorf("offline host: report = %+v, err = %v", got, err)
	}
}
