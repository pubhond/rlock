package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

// An SSH alias; one that started with a dash would be read as a flag.
var validAlias = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,127}$`)

type dataArguments struct {
	Ref     string `json:"ref"`
	Name    string `json:"name"`
	Host    string `json:"host"`
	Unpack  bool   `json:"unpack"`
	Kind    string `json:"kind"`
	About   string `json:"about"`
	Licence string `json:"licence"`
}

// data runs one of the catalog order commands.
func data(action string) func(context.Context, cli, json.RawMessage) (object, error) {
	return func(ctx context.Context, c cli, raw json.RawMessage) (object, error) {
		var a dataArguments
		if err := arguments(raw, &a); err != nil {
			return nil, err
		}
		if a.Host != "" && !validAlias.MatchString(a.Host) {
			return nil, errors.New("host is not an SSH alias")
		}
		args := []string{"catalog", action, "-json"}
		for flag, value := range map[string]string{"-host": a.Host, "-kind": a.Kind, "-about": a.About, "-licence": a.Licence} {
			if value != "" {
				args = append(args, flag+"="+value)
			}
		}
		word := a.Name
		if action == "request" {
			if a.Name != "" {
				args = append(args, "-name="+a.Name)
			}
			if a.Ref != "" {
				word = a.Ref
			}
			if a.Unpack {
				args = append(args, "-unpack")
			}
			if word == "" {
				return nil, errors.New("give a ref, or the name of something known")
			}
		} else if word == "" && action != "status" {
			return nil, errors.New("name is missing")
		}
		if strings.HasPrefix(word, "-") {
			return nil, errors.New("a ref or name cannot start with a dash")
		}
		if word != "" {
			args = append(args, word)
		}
		v, err := c.run(ctx, submitLimit, "", args...)
		return asObject("requests", v, err)
	}
}

var dataName = text("Name of the dataset folder, as data_status shows it")
var dataHost = text("SSH alias of the machine that should have the files. Defaults to this one if it keeps datasets, else the default worker")

var catalogTools = []tool{
	{
		Name:        "request_data",
		Description: "Ask for a model or dataset to be put on a host. Returns at once: state ready comes with the path a job sees; queued or downloading means it is on its way and needs no further action; approval means a person has to allow it. Do not download it another way while it is on its way. Asking twice is safe.",
		InputSchema: schema(nil, object{
			"ref":     text("Where to get it: a HuggingFace org/name or URL, or a file URL. Leave out for something already known by name"),
			"name":    dataName,
			"host":    dataHost,
			"unpack":  object{"type": "boolean", "default": false, "description": "Unpack zip and tar files before it counts as ready"},
			"kind":    object{"type": "string", "enum": []string{"model", "dataset"}},
			"about":   text("What it is, if the source does not say"),
			"licence": text("Its licence, if the source does not say. Do not guess: look it up"),
		}),
		Annotations: object{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
		run:         data("request"),
	},
	{
		Name:        "data_status",
		Description: "How far requested models and datasets are on a host: state, bytes done and in total, and the path once ready. Without a name it lists the whole queue.",
		InputSchema: schema(nil, object{"name": dataName, "host": dataHost}),
		Annotations: readOnly,
		run:         data("status"),
	},
	{
		Name:        "cancel_data",
		Description: "Stop a requested download. What arrived is kept and a retry continues from it.",
		InputSchema: schema([]string{"name"}, object{"name": dataName, "host": dataHost}),
		Annotations: object{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
		run:         data("cancel"),
	},
	{
		Name:        "retry_data",
		Description: "Queue a failed or cancelled download again.",
		InputSchema: schema([]string{"name"}, object{"name": dataName, "host": dataHost}),
		Annotations: object{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
		run:         data("retry"),
	},
}
