package match

import (
	"encoding/json"
	"fmt"
)

// featureOf are the extensions that an older switch under "features" also turns on.
var featureOf = map[string]func(Features) *bool{
	"catalog": func(f Features) *bool { return f.Catalog },
}

// Extension tells whether the extension with this name is switched on, and
// with which settings. "extensions" comes before the older switch.
func (c Config) Extension(name string) (on bool, settings map[string]json.RawMessage, err error) {
	raw, named := c.Extensions[name]
	if !named {
		if old := featureOf[name]; old != nil {
			if set := old(c.Features); set != nil {
				return *set, nil, nil
			}
		}
		return false, nil, nil
	}
	if json.Unmarshal(raw, &on) == nil {
		return on, nil, nil
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return false, nil, fmt.Errorf(`extensions.%s needs true, false or settings with "on"`, name)
	}
	if err := json.Unmarshal(settings["on"], &on); err != nil {
		return false, nil, fmt.Errorf(`extensions.%s needs "on": true or false beside its settings`, name)
	}
	delete(settings, "on")
	return on, settings, nil
}

// ExtensionOn is Extension for one that has no settings of its own.
func (c Config) ExtensionOn(name string) bool {
	on, _, _ := c.Extension(name)
	return on
}
