package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxResult    = 64 << 10
	maxLogBytes  = 64 << 10
	logResult    = 6*maxLogBytes + 16<<10
	defaultBytes = 32 << 10
	defaultTail  = 100
	maxTail      = 5000
	defaultLimit = 20
	maxLimit     = 100
	maxGrace     = 300
)

var (
	validJob = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	streams  = []string{"combined", "stdout", "stderr"}
	statuses = []string{"queued", "running", "succeeded", "failed", "cancelled", "timed_out"}
	finished = statuses[2:]
)

type object = map[string]any

type tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema object `json:"inputSchema"`
	Annotations object `json:"annotations"`

	limit int
	run   func(context.Context, cli, json.RawMessage) (object, error)
}

var tools = []tool{
	{
		Name:        "submit_job",
		Description: "Run a command in a container on the remote GPU worker, using the files of a local checkout. Returns job_id, host and status at once. With detach false it waits for the job to finish and cancels it if this request is cancelled.",
		InputSchema: schema([]string{"image", "command"}, object{
			"image":           text("Image alias from list_base_images, or an image reference"),
			"command":         object{"type": "array", "items": object{"type": "string"}, "minItems": 1, "description": "Program and arguments. No shell is involved unless the program is one"},
			"project":         text("Absolute path of the local checkout to send. Defaults to the directory the server runs in"),
			"cwd":             text("Directory to run in: absolute, or relative to project"),
			"gpu_count":       object{"type": "integer", "minimum": 0, "maximum": maxGPUs, "default": 0, "description": "GPUs to reserve; 0 runs without one"},
			"env":             object{"type": "object", "additionalProperties": object{"type": "string"}, "description": "Environment variables for the container only. Not for secrets: they are visible in process listings"},
			"timeout_sec":     object{"type": "integer", "minimum": 1, "maximum": maxTimeout, "default": defaultTimeout, "description": "Stop the job after it ran this long"},
			"wait_sec":        object{"type": "integer", "minimum": 1, "maximum": maxWait, "default": 86400, "description": "Give up if it has not started after this long in the queue. The answer has a warning when the queue looks longer"},
			"shm_size":        text("Size of /dev/shm, such as 8g"),
			"detach":          object{"type": "boolean", "default": true, "description": "Return as soon as the job is submitted"},
			"idempotency_key": text("Submitting again with the same key and arguments returns the first job instead of starting another. Remembered for 7 days. Changes to files are not compared"),
			"tags":            object{"type": "array", "items": object{"type": "string"}, "maxItems": maxTags, "description": "Labels stored with the job"},
		}),
		Annotations: object{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": true},
		run:         submitJob,
	},
	{
		Name:        "get_job_status",
		Description: "State of one job: status, GPU, exit code, times, log size and artifacts.",
		InputSchema: schema([]string{"job_id"}, object{"job_id": text("Id from submit_job or list_jobs")}),
		Annotations: readOnly,
		run:         jobStatus,
	},
	{
		Name:        "get_job_logs",
		Description: "Part of a job's output. Returns the last lines by default; pass byte_offset to page through the log from a position.",
		InputSchema: schema([]string{"job_id"}, object{
			"job_id":      text("Id from submit_job or list_jobs"),
			"stream":      object{"type": "string", "enum": streams, "default": "combined"},
			"tail_lines":  object{"type": "integer", "minimum": 1, "maximum": maxTail, "description": "Return the last lines. Defaults to 100 when byte_offset is not given"},
			"byte_offset": object{"type": "integer", "minimum": 0, "description": "Read forward from this position"},
			"max_bytes":   object{"type": "integer", "minimum": 1, "maximum": maxLogBytes, "default": defaultBytes},
		}),
		Annotations: readOnly,
		limit:       logResult,
		run:         jobLogs,
	},
	{
		Name:        "cancel_job",
		Description: "Cancel a queued job, or stop a running one and release its GPU.",
		InputSchema: schema([]string{"job_id"}, object{
			"job_id":    text("Id from submit_job or list_jobs"),
			"force":     object{"type": "boolean", "default": false, "description": "Kill the job without waiting for it to stop"},
			"grace_sec": object{"type": "integer", "minimum": 0, "maximum": maxGrace, "description": "Seconds the job gets to stop by itself"},
		}),
		Annotations: object{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": true},
		run:         cancelJob,
	},
	{
		Name:        "edit_job",
		Description: "Change how long a job that is still queued may wait for its turn, or how long it may run.",
		InputSchema: schema([]string{"job_id"}, object{
			"job_id":      text("Id from submit_job or list_jobs"),
			"wait_sec":    object{"type": "integer", "minimum": 1, "maximum": maxWait, "description": "Give up if it has not started after this long, counted from when it was queued"},
			"timeout_sec": object{"type": "integer", "minimum": 1, "maximum": maxTimeout, "description": "Stop the job after it ran this long"},
		}),
		Annotations: object{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
		run:         editJob,
	},
	{
		Name:        "list_jobs",
		Description: "Queued, running and recent jobs.",
		InputSchema: schema(nil, object{
			"status": object{"type": "string", "enum": statuses},
			"limit":  object{"type": "integer", "minimum": 1, "maximum": maxLimit, "default": defaultLimit},
		}),
		Annotations: readOnly,
		run:         listJobs,
	},
	{
		Name:        "gpu_status",
		Description: "GPU memory, load and temperature on the worker, who holds each GPU, the queue and the free disk space.",
		InputSchema: schema(nil, object{}),
		Annotations: readOnly,
		run:         query("gpus", "gpu", "status", "-pc", "-json"),
	},
	{
		Name:        "list_base_images",
		Description: "Container images prepared on the worker, with their aliases and labels.",
		InputSchema: schema(nil, object{}),
		Annotations: readOnly,
		run:         query("images", "images", "-pc", "-json"),
	},
}

var readOnly = object{"readOnlyHint": true, "openWorldHint": true}

func schema(required []string, properties object) object {
	s := object{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func text(description string) object {
	return object{"type": "string", "description": description}
}

func arguments(raw json.RawMessage, into any) error {
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func query(list string, args ...string) func(context.Context, cli, json.RawMessage) (object, error) {
	return func(ctx context.Context, c cli, raw json.RawMessage) (object, error) {
		if err := arguments(raw, &struct{}{}); err != nil {
			return nil, err
		}
		v, err := c.run(ctx, queryLimit, "", args...)
		return asObject(list, v, err)
	}
}

func asObject(list string, v any, err error) (object, error) {
	if err != nil {
		return nil, err
	}
	switch v := v.(type) {
	case object:
		return v, nil
	case []any:
		return object{list: v}, nil
	case nil:
		return object{list: []any{}}, nil
	}
	return nil, errors.New("rlock did not print a JSON object")
}

func (c cli) job(ctx context.Context, limit time.Duration, action, id string, args ...string) (object, error) {
	if !validJob.MatchString(id) {
		return nil, errors.New("job_id is missing or invalid")
	}
	v, err := c.run(ctx, limit, "", append(append([]string{"job", action, id}, args...), "-json")...)
	if err != nil {
		return nil, err
	}
	o, ok := v.(object)
	if !ok {
		return nil, errors.New("rlock did not print a JSON object")
	}
	return o, nil
}

func jobStatus(ctx context.Context, c cli, raw json.RawMessage) (object, error) {
	var in struct {
		JobID string `json:"job_id"`
	}
	if err := arguments(raw, &in); err != nil {
		return nil, err
	}
	return c.job(ctx, queryLimit, "status", in.JobID)
}

func jobLogs(ctx context.Context, c cli, raw json.RawMessage) (object, error) {
	var in struct {
		JobID    string `json:"job_id"`
		Stream   string `json:"stream"`
		Tail     *int   `json:"tail_lines"`
		Offset   *int64 `json:"byte_offset"`
		MaxBytes *int   `json:"max_bytes"`
	}
	if err := arguments(raw, &in); err != nil {
		return nil, err
	}
	if in.Stream == "" {
		in.Stream = streams[0]
	}
	if in.MaxBytes == nil {
		in.MaxBytes = new(defaultBytes)
	}
	if in.Tail == nil && in.Offset == nil {
		in.Tail = new(defaultTail)
	}
	switch {
	case !slices.Contains(streams, in.Stream):
		return nil, fmt.Errorf("stream must be one of %s", strings.Join(streams, ", "))
	case *in.MaxBytes < 1 || *in.MaxBytes > maxLogBytes:
		return nil, fmt.Errorf("max_bytes must be from 1 to %d", maxLogBytes)
	case in.Tail != nil && (*in.Tail < 1 || *in.Tail > maxTail):
		return nil, fmt.Errorf("tail_lines must be from 1 to %d", maxTail)
	case in.Offset != nil && *in.Offset < 0:
		return nil, errors.New("byte_offset must not be negative")
	}
	args := []string{"-stream", in.Stream}
	if in.Tail != nil {
		args = append(args, "-tail", strconv.Itoa(*in.Tail))
	}
	if in.Offset != nil {
		args = append(args, "-offset", strconv.FormatInt(*in.Offset, 10))
	}
	return c.job(ctx, queryLimit, "logs", in.JobID, append(args, "-max-bytes", strconv.Itoa(*in.MaxBytes))...)
}

func cancelJob(ctx context.Context, c cli, raw json.RawMessage) (object, error) {
	var in struct {
		JobID string `json:"job_id"`
		Force bool   `json:"force"`
		Grace *int   `json:"grace_sec"`
	}
	if err := arguments(raw, &in); err != nil {
		return nil, err
	}
	var args []string
	limit := queryLimit
	if in.Grace != nil {
		if *in.Grace < 0 || *in.Grace > maxGrace {
			return nil, fmt.Errorf("grace_sec must be from 0 to %d", maxGrace)
		}
		args = append(args, "-grace", seconds(*in.Grace))
		limit += time.Duration(*in.Grace) * time.Second
	}
	if in.Force {
		args = append(args, "-force")
	}
	return c.job(ctx, limit, "cancel", in.JobID, args...)
}

func editJob(ctx context.Context, c cli, raw json.RawMessage) (object, error) {
	var in struct {
		JobID   string `json:"job_id"`
		Wait    *int   `json:"wait_sec"`
		Timeout *int   `json:"timeout_sec"`
	}
	if err := arguments(raw, &in); err != nil {
		return nil, err
	}
	var args []string
	if in.Wait != nil {
		if *in.Wait < 1 || *in.Wait > maxWait {
			return nil, fmt.Errorf("wait_sec must be from 1 to %d", maxWait)
		}
		args = append(args, "-wait", seconds(*in.Wait))
	}
	if in.Timeout != nil {
		if *in.Timeout < 1 || *in.Timeout > maxTimeout {
			return nil, fmt.Errorf("timeout_sec must be from 1 to %d", maxTimeout)
		}
		args = append(args, "-timeout", seconds(*in.Timeout))
	}
	if len(args) == 0 {
		return nil, errors.New("give wait_sec or timeout_sec")
	}
	return c.job(ctx, queryLimit, "edit", in.JobID, args...)
}

func listJobs(ctx context.Context, c cli, raw json.RawMessage) (object, error) {
	in := struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}{Limit: defaultLimit}
	if err := arguments(raw, &in); err != nil {
		return nil, err
	}
	if in.Limit < 1 || in.Limit > maxLimit {
		return nil, fmt.Errorf("limit must be from 1 to %d", maxLimit)
	}
	// Batches are no container jobs, and the other tools here do not take them.
	args := []string{"job", "list", "-no-batches", "-limit", strconv.Itoa(in.Limit)}
	if in.Status != "" {
		if !slices.Contains(statuses, in.Status) {
			return nil, fmt.Errorf("status must be one of %s", strings.Join(statuses, ", "))
		}
		args = append(args, "-status", in.Status)
	}
	v, err := c.run(ctx, queryLimit, "", append(args, "-json")...)
	return asObject("jobs", v, err)
}

func seconds(n int) string {
	return strconv.Itoa(n) + "s"
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callResult struct {
	Content    []content `json:"content"`
	Structured object    `json:"structuredContent,omitempty"`
	IsError    bool      `json:"isError,omitempty"`
}

func toolResult(o object, limit int, err error) callResult {
	var data []byte
	if err == nil {
		o, data, err = bounded(o, cmp.Or(limit, maxResult))
	}
	if err != nil {
		return callResult{Content: []content{{"text", err.Error()}}, IsError: true}
	}
	return callResult{Content: []content{{"text", string(data)}}, Structured: o}
}

func bounded(o object, limit int) (object, []byte, error) {
	data, err := encode(o)
	for keep := 4096; err == nil && len(data) > limit; keep /= 2 {
		if keep == 0 {
			return nil, nil, fmt.Errorf("the result is over %d bytes", limit)
		}
		o = shorten(o, keep).(object)
		o["mcp_truncated"] = true
		data, err = encode(o)
	}
	return o, data, err
}

func shorten(v any, keep int) any {
	switch v := v.(type) {
	case string:
		if len(v) > keep {
			return strings.ToValidUTF8(v[:keep], "") + "…"
		}
	case []any:
		short := make([]any, 0, min(len(v), keep))
		for _, item := range v[:min(len(v), keep)] {
			short = append(short, shorten(item, keep))
		}
		return short
	case object:
		short := make(object, len(v))
		for k, item := range v {
			short[k] = shorten(item, keep)
		}
		return short
	}
	return v
}
