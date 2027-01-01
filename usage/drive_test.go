package usage_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/usage"
)

func TestDriveFile(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		input string
		age   time.Duration
		want  int64
		fails bool
	}{
		"last one counts":          {input: "free 9000000000\r\nfree 2781184\r\n", want: 2781184},
		"between temperatures":     {input: "85\nfree 2781184\n85\n", want: 2781184},
		"completely full":          {input: "free 0\n", want: 0},
		"nonsense is ignored":      {input: "free 7\nfree\nfree -1\nfree lots\nfull 3\n", want: 7},
		"only temperatures":        {input: "85\n", fails: true},
		"too old":                  {input: "free 7\n", age: 2 * time.Minute, fails: true},
		"a little old still works": {input: "free 7\n", age: 30 * time.Second, want: 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			path := usage.DriveFile(home)
			if err := usage.SaveReadings(strings.NewReader(tc.input), home); err != nil {
				t.Fatal(err)
			}
			if tc.age > 0 {
				then := time.Now().Add(-tc.age)
				if err := os.Chtimes(path, then, then); err != nil {
					t.Fatal(err)
				}
			}
			got, err := usage.ReadDrive(path)
			if got != tc.want || (err != nil) != tc.fails {
				t.Errorf("free space = %d, %v; want %d, failure %v", got, err, tc.want, tc.fails)
			}
		})
	}
}
