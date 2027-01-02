package dashboard

import "time"

// LookEvery makes Background read the set of extensions this often, until the test ends.
func LookEvery(t interface{ Cleanup(func()) }, d time.Duration) {
	old := backgroundLook
	backgroundLook = d
	t.Cleanup(func() { backgroundLook = old })
}

// Patterns are the routes of the dashboard, as the mux knows them.
func Patterns() []string {
	var all []string
	for _, r := range (Server{}).routes() {
		all = append(all, r.pattern)
	}
	return all
}
