// Package extensions lists the extensions that are compiled into rlock.
package extensions

import (
	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/extensions/catalog"
)

// Bundled are the extensions that come with rlock. Each is off until the
// global config switches it on.
func Bundled() []ext.Bundled {
	return []ext.Bundled{catalog.Extension}
}
