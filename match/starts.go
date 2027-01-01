package match

import (
	"path"
	"slices"
	"strings"
)

func StartsWorker(command string) bool { return startsWorker(command, 0) }

func startsWorker(command string, depth int) bool {
	for _, segment := range Segments(stripHeredocs(command)) {
		ws := words(segment)
		if len(ws) == 0 {
			continue
		}
		if isShellC(ws) && depth < maxShellDepth && startsWorker(unquote(ws[2]), depth+1) {
			return true
		}
		if path.Base(ws[0]) == "rlock" && len(ws) > 1 && ws[1] == "run" && depth < maxShellDepth {
			if i := slices.Index(ws, "--"); i > 0 && startsWorker(strings.Join(ws[i+1:], " "), depth+1) {
				return true
			}
		}
		if path.Base(ws[0]) == "rlock" && len(ws) > 2 && ws[1] == "ec2" && (ws[2] == "up" || ws[2] == "start") {
			return true
		}
	}
	return false
}
