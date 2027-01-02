package match

// Paths names the folders of this machine, under "paths" in the global config.
// The words are not final. They are all in this file, so a rename stays small.
type Paths struct {
	// ProjectRoots and Projects are read and checked. Nothing uses them yet.
	ProjectRoots []string            `json:"project_roots,omitempty"`
	Projects     map[string]string   `json:"projects,omitempty"`
	Data         map[string]DataPath `json:"data,omitempty"`
}

// DataPath is one named folder with data, and who may write it.
type DataPath struct {
	Dir        string   `json:"dir"`
	Write      string   `json:"write,omitempty"`
	Projects   []string `json:"projects,omitempty"`
	Extensions []string `json:"extensions,omitempty"`
	Env        string   `json:"env,omitempty"`
	Mount      string   `json:"mount,omitempty"`
}
