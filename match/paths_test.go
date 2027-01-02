package match

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathsAreSetByTheGlobalConfigOnly(t *testing.T) {
	t.Parallel()
	const paths = `{"paths":{"project_roots":["~/work/*"],"projects":{"shop":"~/clients/shop"},"data":{"hf":{"dir":"/mnt/data/hf","write":"shared","projects":["app"],"extensions":["example"],"env":"HF_HOME","mount":"/mnt/data"}}}}`
	for name, tc := range map[string]struct {
		global, project string
		want            int
	}{
		"global":      {global: paths, project: `{}`, want: 1},
		"project":     {global: `{}`, project: paths},
		"not changed": {global: paths, project: `{"paths":{"data":{"hf":{"dir":"/tmp"},"more":{"dir":"/tmp"}}}}`, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			global := filepath.Join(dir, "config.json")
			for path, text := range map[string]string{global: tc.global, filepath.Join(dir, ProjectFile): tc.project} {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := Load(global, dir)
			if err != nil || len(cfg.Paths.Data) != tc.want {
				t.Fatalf("paths %+v err %v, want %d names", cfg.Paths, err, tc.want)
			}
			if tc.want == 0 {
				return
			}
			hf := cfg.Paths.Data["hf"]
			if hf.Dir != "/mnt/data/hf" || hf.Write != "shared" || hf.Env != "HF_HOME" || hf.Mount != "/mnt/data" || len(hf.Projects) != 1 || len(hf.Extensions) != 1 {
				t.Errorf("hf = %+v", hf)
			}
			if len(cfg.Paths.ProjectRoots) != 1 || cfg.Paths.Projects["shop"] != "~/clients/shop" {
				t.Errorf("projects = %+v", cfg.Paths)
			}
		})
	}
}
