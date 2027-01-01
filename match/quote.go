package match

import "strings"

const shellSpecial = " \t\n\"'$`\\|&;<>(){}*?[]~!#"

func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func Join(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = a
		if a == "" || strings.ContainsAny(a, shellSpecial) {
			out[i] = Quote(a)
		}
	}
	return strings.Join(out, " ")
}
