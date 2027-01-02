package dashboard

import "time"

// LookEvery makes Background read the set of extensions this often, until the test ends.
func LookEvery(t interface{ Cleanup(func()) }, d time.Duration) {
	old := backgroundLook
	backgroundLook = d
	t.Cleanup(func() { backgroundLook = old })
}
