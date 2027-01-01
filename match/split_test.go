package match_test

import (
	"slices"
	"testing"

	"github.com/pubhond/rlock/match"
)

func TestSegments(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		command string
		want    []string
	}{
		"one command":                    {command: "go test ./...", want: []string{"go test ./..."}},
		"each separator":                 {command: "a && b || c; d | e & (f)\ng", want: []string{"a", "b", "c", "d", "e", "f", "g"}},
		"separators in quotes stay":      {command: `echo "a && b" 'c; d' | tee`, want: []string{`echo "a && b" 'c; d'`, "tee"}},
		"an escaped quote ends nothing":  {command: `echo "a \" && b" && c`, want: []string{`echo "a \" && b"`, "c"}},
		"a backslash in single quotes":   {command: `echo 'a \' && b`, want: []string{`echo 'a \'`, "b"}},
		"an escaped separator stays":     {command: `echo a \&\& b; c`, want: []string{`echo a \&\& b`, "c"}},
		"a quote that never ends":        {command: `a && echo "b && c`, want: []string{"a", `echo "b && c`}},
		"a backslash at the end":         {command: `a; b \`, want: []string{"a", `b \`}},
		"other alphabets":                {command: "echo é; écho “x”", want: []string{"echo é", "écho “x”"}},
		"nothing between two separators": {command: ";; a ; ;", want: []string{"a"}},
		"empty":                          {command: "", want: nil},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := match.Segments(tc.command); !slices.Equal(got, tc.want) {
				t.Errorf("Segments(%q) = %q, want %q", tc.command, got, tc.want)
			}
		})
	}
}
