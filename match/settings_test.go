package match

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestQueueSettings(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		text  string
		fair  bool
		hold  float64
		extra string
	}{
		"off by default": {text: `{"jobs":6}`},
		"both":           {text: `{"jobs":6,"fair":true,"hold_memory":0.5,"must_finish_extra":"3g"}`, fair: true, hold: 0.5, extra: "3g"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path, t.TempDir())
			if err != nil || cfg.Fair != tc.fair || cfg.HoldMemory != tc.hold || cfg.MustFinishExtra != tc.extra {
				t.Errorf("fair %v hold %v err %v", cfg.Fair, cfg.HoldMemory, err)
			}
		})
	}
}

func TestFastLaneLimits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		global, project string
		want            FastLaneLimits
	}{
		"not set":                      {global: `{}`, project: `{}`},
		"global":                       {global: `{"fast_lane_limits":{"seconds":60,"cores":8,"memory_gb":1.5}}`, project: `{}`, want: FastLaneLimits{Seconds: 60, Cores: 8, MemoryGB: 1.5}},
		"the project changes only one": {global: `{"fast_lane_limits":{"seconds":60,"cores":8}}`, project: `{"fast_lane_limits":{"cores":2}}`, want: FastLaneLimits{Seconds: 60, Cores: 2}},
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
			if err != nil || cfg.FastLaneLimits != tc.want {
				t.Errorf("limits %+v err %v, want %+v", cfg.FastLaneLimits, err, tc.want)
			}
		})
	}
}

func TestDrawPatternsAreGlobal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	global := filepath.Join(dir, "config.json")
	for path, text := range map[string]string{global: `{"draw":{"browser":["a"],"tests":["b"],"checks":["c"]}}`, filepath.Join(dir, ProjectFile): `{"draw":{"browser":["d"]}}`} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := Load(global, dir)
	want := DrawPatterns{Browser: []string{"a"}, Tests: []string{"b"}, Checks: []string{"c"}}
	if err != nil || !reflect.DeepEqual(cfg.Draw, want) {
		t.Errorf("draw %+v err %v, want %+v", cfg.Draw, err, want)
	}
}
