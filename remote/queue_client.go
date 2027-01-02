package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// A request is described by its provider on the other side, which takes a while.
const queueTime = 2 * time.Minute

// TellQueue hands an order to "rlock catalog queue" on a configured host, over
// stdin so that nothing of it reaches a shell, and reads the answer.
func TellQueue(ctx context.Context, configPath, host string, order, answer any) (string, error) {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return "", err
	}
	if host == "" {
		host = cfg.Host
	}
	if err := configured(cfg.Targets(), host); err != nil {
		return host, err
	}
	data, err := json.Marshal(order)
	if err != nil {
		return host, err
	}
	ctx, cancel := context.WithTimeout(ctx, queueTime)
	defer cancel()
	args := append(strings.Fields(sshOptions), host, Plan{UserBinary: cfg.UserBinary}.binary(), "catalog", "queue")
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if exit.ExitCode() == sshFailed {
			return host, fmt.Errorf("%s: %w", host, ErrUnavailable)
		}
		said := strings.TrimPrefix(strings.TrimSpace(string(exit.Stderr)), "[rlock] ")
		return host, fmt.Errorf("%s: %s", host, said)
	}
	if err != nil {
		return host, fmt.Errorf("%s: %w", host, err)
	}
	return host, json.Unmarshal(out, answer)
}

func configured(hosts []string, host string) error {
	for _, h := range hosts {
		if h == host && validHost.MatchString(h) {
			return nil
		}
	}
	return fmt.Errorf("%q is not a host in remote.json, only: %s", host, strings.Join(hosts, ", "))
}
