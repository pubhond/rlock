package match

import (
	"regexp"
	"slices"
	"strings"
)

// UsesPorts tells whether a command, or a script it runs, matches a pattern
// under "ports" or looks like it opens a browser. Such runs take turns.
func (m *Matcher) UsesPorts(command string, scripts []string) bool {
	hit := func(text string) bool {
		return browserRe.MatchString(text) || slices.ContainsFunc(m.ports, func(re *regexp.Regexp) bool { return re.MatchString(text) })
	}
	return hit(command) || slices.ContainsFunc(scripts, func(p string) bool {
		text, ok := readScript(p)
		return !ok || hit(withoutComments(text))
	})
}

func (m *Matcher) isQuick(text string) bool {
	return slices.ContainsFunc(m.quick, func(re *regexp.Regexp) bool { return re.MatchString(text) })
}

// quickName groups the runs of one kind, so that they are judged together.
func quickName(ws []string) string {
	if kinds := stepAt(ws); kinds != "" {
		return kinds
	}
	return strings.Join(slices.DeleteFunc(slices.Clone(ws), func(w string) bool { return strings.Contains(w, "/") }), " ")
}
