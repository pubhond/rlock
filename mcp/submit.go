package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pubhond/rlock/remote"
)

const (
	submitLimit    = 30 * time.Minute
	cancelLimit    = time.Minute
	defaultTimeout = 3600
	maxTimeout     = 86400
	maxWait        = 259200 // 72h, as rlock run allows a detached job
	maxGPUs        = 64
	maxTags        = 32
	maxTag         = 128
	maxKey         = 256
	pollFailures   = 5
	exitUnknown    = 125
	exitSignal     = 130
)

var (
	pollEvery  = 3 * time.Second
	validImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@+-]{0,511}$`)
	validShm   = regexp.MustCompile(`^[1-9][0-9]{0,15}[bkmgBKMG]?$`)
	validEnv   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type submission struct {
	Dir     string            `json:"dir"`
	Image   string            `json:"image"`
	Command []string          `json:"command"`
	GPUs    int               `json:"gpus"`
	Env     map[string]string `json:"env"`
	Timeout int               `json:"timeout"`
	Wait    int               `json:"wait,omitempty"`
	ShmSize string            `json:"shm_size"`
	Tags    []string          `json:"tags"`
}

func submitJob(ctx context.Context, c cli, raw json.RawMessage) (object, error) {
	in := struct {
		Image   string            `json:"image"`
		Command []string          `json:"command"`
		Project string            `json:"project"`
		Cwd     string            `json:"cwd"`
		GPUs    int               `json:"gpu_count"`
		Env     map[string]string `json:"env"`
		Timeout int               `json:"timeout_sec"`
		Wait    int               `json:"wait_sec"`
		ShmSize string            `json:"shm_size"`
		Detach  bool              `json:"detach"`
		Key     string            `json:"idempotency_key"`
		Tags    []string          `json:"tags"`
	}{Timeout: defaultTimeout, Detach: true}
	if err := arguments(raw, &in); err != nil {
		return nil, err
	}
	sub := submission{Image: in.Image, Command: in.Command, GPUs: in.GPUs, Env: in.Env, Timeout: in.Timeout, Wait: in.Wait, ShmSize: in.ShmSize, Tags: in.Tags}
	if err := sub.check(); err != nil {
		return nil, err
	}
	if !printable(in.Key, maxKey) {
		return nil, fmt.Errorf("idempotency_key must be at most %d printable characters", maxKey)
	}
	var err error
	if sub.Dir, err = directory(in.Project, in.Cwd); err != nil {
		return nil, err
	}
	job, started, err := c.submitOnce(ctx, sub, in.Key)
	if err != nil || in.Detach {
		return job, err
	}
	return c.await(ctx, job, started)
}

func (s submission) check() error {
	switch {
	case s.Image == "":
		return errors.New("image is required")
	case !validImage.MatchString(s.Image):
		return errors.New("image is not a valid image name")
	case len(s.Command) == 0 || s.Command[0] == "":
		return errors.New("command is required")
	case slices.ContainsFunc(s.Command, func(arg string) bool { return strings.ContainsRune(arg, 0) }):
		return errors.New("command must not contain NUL")
	case s.GPUs < 0 || s.GPUs > maxGPUs:
		return fmt.Errorf("gpu_count must be from 0 to %d", maxGPUs)
	case s.Timeout < 1 || s.Timeout > maxTimeout:
		return fmt.Errorf("timeout_sec must be from 1 to %d", maxTimeout)
	case s.Wait < 0 || s.Wait > maxWait:
		return fmt.Errorf("wait_sec must be from 1 to %d", maxWait)
	case s.ShmSize != "" && !validShm.MatchString(s.ShmSize):
		return errors.New("shm_size must be a size such as 512m or 8g")
	case len(s.Tags) > maxTags:
		return fmt.Errorf("at most %d tags are allowed", maxTags)
	case slices.ContainsFunc(s.Tags, func(tag string) bool { return tag == "" || !printable(tag, maxTag) }):
		return fmt.Errorf("tags must be 1 to %d printable characters", maxTag)
	}
	for name, value := range s.Env {
		if !validEnv.MatchString(name) {
			return fmt.Errorf("invalid environment variable name %q", name)
		}
		if strings.ContainsRune(value, 0) {
			return fmt.Errorf("environment variable %s must not contain NUL", name)
		}
	}
	return nil
}

func printable(s string, limit int) bool {
	return len(s) <= limit && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

func directory(project, cwd string) (string, error) {
	if project != "" && !filepath.IsAbs(project) {
		return "", errors.New("project must be an absolute path")
	}
	dir := cwd
	if !filepath.IsAbs(dir) {
		base := project
		if base == "" {
			var err error
			if base, err = os.Getwd(); err != nil {
				return "", err
			}
		}
		dir = filepath.Join(base, cwd)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("cwd: %w", err)
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	if project != "" {
		root, err := filepath.EvalSymlinks(project)
		if err != nil {
			return "", fmt.Errorf("project: %w", err)
		}
		if rel, err := filepath.Rel(root, real); err != nil || !filepath.IsLocal(rel) {
			return "", errors.New("cwd is outside project")
		}
	}
	return filepath.Clean(dir), nil
}

func (s submission) args() []string {
	args := []string{"run", "-target", "pc", "-image", s.Image}
	if s.GPUs > 0 {
		args = append(args, "-gpu", strconv.Itoa(s.GPUs))
	}
	if s.ShmSize != "" {
		args = append(args, "-shm-size", s.ShmSize)
	}
	args = append(args, "-timeout", seconds(s.Timeout))
	if s.Wait > 0 {
		args = append(args, "-wait", seconds(s.Wait))
	}
	for _, name := range slices.Sorted(maps.Keys(s.Env)) {
		args = append(args, "-env", name+"="+s.Env[name])
	}
	for _, tag := range s.Tags {
		args = append(args, "-tag", tag)
	}
	return append(append(args, "-detach", "--"), s.Command...)
}

func (c cli) submitOnce(ctx context.Context, sub submission, key string) (object, bool, error) {
	if key == "" {
		job, _, err := c.submit(ctx, sub)
		return job, true, err
	}
	k, err := openKey(ctx, key)
	if err != nil {
		return nil, false, fmt.Errorf("idempotency_key: %w", err)
	}
	defer k.close()
	hash, err := sub.fingerprint()
	if err != nil {
		return nil, false, err
	}
	old, err := k.read()
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("idempotency_key: %w", err)
	case old != nil && old.Request != hash:
		return nil, false, errors.New("this idempotency_key was used for a job with other arguments")
	case old != nil && old.JobID == "":
		return nil, false, errors.New("an earlier submission with this idempotency_key was interrupted and may have started a job; check list_jobs before submitting with a new key")
	case old != nil:
		job := object{"job_id": old.JobID, "host": old.Host, "status": "unknown", "deduplicated": true}
		if now, err := c.job(ctx, queryLimit, "status", old.JobID); err == nil && now["status"] != nil {
			job["status"] = now["status"]
		}
		return job, false, nil
	}
	if err := k.write(keyRecord{Request: hash}); err != nil {
		return nil, false, fmt.Errorf("idempotency_key: %w", err)
	}
	job, unsent, err := c.submit(ctx, sub)
	if unsent {
		return nil, false, errors.Join(err, k.clear())
	}
	if id, _ := job["job_id"].(string); id != "" {
		host, _ := job["host"].(string)
		if failed := k.write(keyRecord{Request: hash, JobID: id, Host: host}); failed != nil && err == nil {
			job["warning"] = "the idempotency_key could not be saved: " + failed.Error()
		}
	}
	return job, true, err
}

func (c cli) submit(ctx context.Context, sub submission) (job object, unsent bool, err error) {
	v, err := c.run(ctx, submitLimit, sub.Dir, sub.args()...)
	job, _ = v.(object)
	id, _ := job["job_id"].(string)
	if !validJob.MatchString(id) {
		if failed, ok := errors.AsType[*cliError](err); ok && failed.unsent() {
			return nil, true, err
		}
		return nil, false, fmt.Errorf("rlock returned no job_id, so the job may or may not have started; check list_jobs: %w", cmp.Or(err, errors.New("job_id is missing")))
	}
	if ctx.Err() != nil {
		return job, false, c.abort(ctx, id)
	}
	return job, false, nil
}

func (e *cliError) unsent() bool {
	switch {
	case !e.started:
		return true
	case e.code == exitUnknown:
		return strings.Contains(e.stderr, remote.ErrUnavailable.Error()) || strings.Contains(e.stderr, remote.ErrNotSent.Error())
	}
	return e.code > 0 && e.code != exitSignal
}

func (c cli) await(ctx context.Context, job object, started bool) (object, error) {
	id := job["job_id"].(string)
	for failures := 0; ; {
		now, err := c.job(ctx, queryLimit, "status", id)
		if ctx.Err() == nil {
			status, _ := now["status"].(string)
			switch {
			case err == nil && slices.Contains(finished, status):
				for name, value := range job {
					if _, ok := now[name]; !ok {
						now[name] = value
					}
				}
				return now, nil
			case err == nil:
				failures = 0
			default:
				if failures++; failures == pollFailures {
					return nil, fmt.Errorf("lost track of job %s, which was not cancelled; try get_job_status: %w", id, err)
				}
			}
		}
		select {
		case <-ctx.Done():
			if !started {
				return nil, fmt.Errorf("stopped waiting for job %s, which another request started: %w", id, context.Cause(ctx))
			}
			return nil, c.abort(ctx, id)
		case <-time.After(pollEvery):
		}
	}
}

func (c cli) abort(ctx context.Context, id string) error {
	if _, err := c.job(context.WithoutCancel(ctx), cancelLimit, "cancel", id); err != nil {
		return fmt.Errorf("%w; job %s could not be cancelled: %w", context.Cause(ctx), id, err)
	}
	return fmt.Errorf("%w; job %s was cancelled", context.Cause(ctx), id)
}
