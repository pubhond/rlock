package match

import (
	"regexp"
	"slices"
)

var browserRe = regexp.MustCompile(`(?i)e2e|playwright|cypress|browser|chromium|webkit`)

func UsesBrowser(command string, steps []string) bool {
	return browserRe.MatchString(command) || slices.ContainsFunc(steps, browserRe.MatchString)
}
