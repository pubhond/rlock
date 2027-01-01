package mcp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	maxOutput  = 2 << 20
	maxStderr  = 4 << 10
	queryLimit = time.Minute
	stopLimit  = 10 * time.Second
)

type cli struct {
	exe string
}

type cliError struct {
	started bool
	code    int
	stderr  string
	err     error
}

func (e *cliError) Error() string {
	text := "rlock failed: " + e.err.Error()
	if e.stderr != "" {
		text += "\n" + e.stderr
	}
	return text
}

func (e *cliError) Unwrap() error {
	return e.err
}

// run returns what rlock printed as JSON. After a failure it still returns that,
// if there was any, next to a *cliError.
func (c cli) run(ctx context.Context, limit time.Duration, dir string, args ...string) (any, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, limit, fmt.Errorf("no answer within %s", limit))
	defer cancel()
	cmd := exec.CommandContext(ctx, c.exe, args...)
	cmd.Dir = dir
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = stopLimit
	stdout, stderr := head{max: maxOutput}, tail{max: maxStderr}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		err = nil
	}
	v, invalid := stdout.value()
	if err != nil {
		failed := &cliError{started: cmd.Process != nil, code: -1, stderr: stderr.String(), err: cmp.Or(context.Cause(ctx), err)}
		if cmd.ProcessState != nil {
			failed.code = cmd.ProcessState.ExitCode()
		}
		return v, failed
	}
	return v, invalid
}

type head struct {
	data []byte
	max  int
	over bool
}

func (h *head) Write(data []byte) (int, error) {
	if h.over = h.over || len(h.data)+len(data) > h.max; !h.over {
		h.data = append(h.data, data...)
	}
	return len(data), nil
}

func (h *head) value() (any, error) {
	if h.over {
		return nil, fmt.Errorf("rlock printed more than %d bytes", h.max)
	}
	dec := json.NewDecoder(bytes.NewReader(h.data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, errors.New("rlock did not print JSON")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("rlock printed more than one JSON value")
	}
	return v, nil
}

type tail struct {
	data []byte
	max  int
}

func (t *tail) Write(data []byte) (int, error) {
	t.data = append(t.data, data...)
	if over := len(t.data) - t.max; over > 0 {
		t.data = append(t.data[:0], t.data[over:]...)
	}
	return len(data), nil
}

func (t *tail) String() string {
	return strings.TrimSpace(strings.ToValidUTF8(string(t.data), "\uFFFD"))
}
