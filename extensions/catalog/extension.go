package catalog

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/pubhond/rlock/ext"
)

//go:embed extension.json
var manifest []byte

//go:embed ui.js
var files embed.FS

// Extension is the catalog as a part of rlock that is off until it is switched on.
var Extension = ext.Bundled{
	Manifest: manifest,
	Files:    files,
	New: func(h ext.Host, _ map[string]json.RawMessage) ext.Extension {
		// The commands of one process all have the same host.
		setHost.Do(func() { host = h })
		return extension{h}
	},
}

var setHost sync.Once

type extension struct{ host ext.Host }

func (extension) Command(_ context.Context, args []string) int { return catalogCmd(args[1:]) }

func (extension) Background(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// An SSH alias; one that started with a dash would be read as a flag.
var validAlias = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,127}$`)

var toolActions = map[string]string{"request_data": "request", "data_status": "status", "cancel_data": "cancel", "retry_data": "retry"}

// Tool does what rlock catalog request, status, cancel and retry do.
func (extension) Tool(ctx context.Context, name string, raw json.RawMessage) (any, error) {
	action, ok := toolActions[name]
	if !ok {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	var a struct {
		Ref     string `json:"ref"`
		Name    string `json:"name"`
		Host    string `json:"host"`
		Unpack  bool   `json:"unpack"`
		Kind    string `json:"kind"`
		About   string `json:"about"`
		Licence string `json:"licence"`
	}
	if raw = bytes.TrimSpace(raw); len(raw) > 0 && string(raw) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
	}
	if a.Host != "" && !validAlias.MatchString(a.Host) {
		return nil, errors.New("host is not an SSH alias")
	}
	order := queueOrder{Action: action, Kind: a.Kind, About: a.About, Licence: a.Licence}
	word := a.Name
	switch {
	case action == "request":
		order.Name, order.Unpack = a.Name, a.Unpack
		if a.Ref != "" {
			word = a.Ref
		}
		if word == "" {
			return nil, errors.New("give a ref, or the name of something known")
		}
	case word == "" && action != "status":
		return nil, errors.New("name is missing")
	}
	if strings.HasPrefix(word, "-") {
		return nil, errors.New("a ref or name cannot start with a dash")
	}
	return submit(ctx, a.Host, order, word)
}
