package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pubhond/rlock/ext"
)

// extensionLimit is how long a tool of an extension may take.
const extensionLimit = 5 * time.Minute

// extensionTools are the tools of the extensions that are on.
func extensionTools(on []*ext.Loaded) []tool {
	var all []tool
	for _, l := range on {
		for _, t := range l.Tools {
			schema := object{"type": "object"}
			if len(t.Input) > 0 {
				// The manifest was checked when it was read.
				json.Unmarshal(t.Input, &schema)
			}
			// What the manifest does not say is left out, and a client then takes the careful side.
			notes := object{"readOnlyHint": t.ReadOnly}
			if t.OpenWorld != nil {
				notes["openWorldHint"] = *t.OpenWorld
			}
			if !t.ReadOnly {
				notes["idempotentHint"] = t.Idempotent
				if t.Destructive != nil {
					notes["destructiveHint"] = *t.Destructive
				}
			}
			all = append(all, tool{Name: t.Name, Description: t.Description, InputSchema: schema, Annotations: notes, run: callExtension(l, t.Name)})
		}
	}
	return all
}

// callExtension asks the extension, and does not wait for one that hangs or fails.
func callExtension(l *ext.Loaded, name string) func(context.Context, cli, json.RawMessage) (object, error) {
	return func(ctx context.Context, _ cli, raw json.RawMessage) (object, error) {
		ctx, stop := context.WithTimeout(ctx, extensionLimit)
		defer stop()
		type answer struct {
			value any
			err   error
		}
		done := make(chan answer, 1)
		go func() {
			defer func() {
				if p := recover(); p != nil {
					done <- answer{err: fmt.Errorf("the extension %s failed: %v", l.Name, p)}
				}
			}()
			v, err := l.Ext().Tool(ctx, name, raw)
			done <- answer{v, err}
		}()
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, fmt.Errorf("the extension %s did not answer in %s", l.Name, extensionLimit)
			}
			return nil, context.Cause(ctx)
		case a := <-done:
			if a.err != nil {
				return nil, a.err
			}
			data, err := json.Marshal(a.value)
			if err != nil {
				return nil, err
			}
			var o object
			if json.Unmarshal(data, &o) != nil || o == nil {
				return object{"result": json.RawMessage(data)}, nil
			}
			return o, nil
		}
	}
}

// ToolNames are the names of the tools of the core, which no extension may use.
func ToolNames() []string {
	var names []string
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return names
}
