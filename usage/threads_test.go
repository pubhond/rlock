package usage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadThreads(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files   map[string]string
		want    Threads
		limited bool
		tight   bool
	}{
		"no files":           {},
		"no limit":           {files: map[string]string{"pids.current": "900\n", "pids.max": "max\n"}},
		"plenty left":        {files: map[string]string{"pids.current": "1321\n", "pids.max": "4096\n", "pids.events": "max 747\n"}, want: Threads{1321, 4096, 747}, limited: true},
		"nearly full":        {files: map[string]string{"pids.current": "3600\n", "pids.max": "4096\n"}, want: Threads{3600, 4096, 0}, limited: true, tight: true},
		"a small container":  {files: map[string]string{"pids.current": "20\n", "pids.max": "100\n"}, want: Threads{20, 100, 0}, limited: true},
		"no count, no limit": {files: map[string]string{"pids.max": "100\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for file, text := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, limited := ReadThreads(dir)
			if got != tc.want || limited != tc.limited || limited && got.Tight() != tc.tight {
				t.Errorf("got %+v %v tight %v", got, limited, got.Tight())
			}
		})
	}
}
