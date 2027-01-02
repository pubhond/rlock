package match_test

import (
	"strings"
	"testing"
	"time"

	"github.com/pubhond/rlock/match"
)

func TestPaidStartIsQuick(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"open substitutions in heredocs": strings.Repeat("cat > f <<EOF\nx $( y\nEOF\n", 21),
		"open arithmetic in heredocs":    strings.Repeat("cat > f <<EOF\nx $(( y\nEOF\n", 21),
		"open parentheses":               strings.Repeat("((a ", 1<<15),
		"open arithmetic":                strings.Repeat("$((a ", 1<<15),
		"heredocs without an end":        strings.Repeat("cat <<X\n", 1<<15),
		"variables":                      strings.Repeat("$x run ", 1<<15),
		"plain text":                     strings.Repeat("some words ", 1<<16),
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			if got := match.PaidStart(text); got != "" {
				t.Errorf("PaidStart = %q", got)
			}
			if took := time.Since(start); took > time.Second {
				t.Errorf("took %v for %d bytes", took, len(text))
			}
		})
	}
}
