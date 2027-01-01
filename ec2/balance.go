package ec2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
)

type peer struct {
	SSH      []string `json:"ssh"`
	Projects []string `json:"projects"`
}

func (c Config) balance(ctx context.Context, pool []member) (int, error) {
	settings := filepath.Join(c.dir, "steal.json")
	if _, err := os.Stat(settings); err != nil {
		return 2, fmt.Errorf("enable work stealing in %s: %w", settings, err)
	}
	peers := map[string]peer{}
	var failed error
	for _, m := range pool {
		conn, state, err := m.config.connect(ctx, false)
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("worker %s: %w", m.name, err))
			continue
		}
		if state != "running" {
			continue
		}
		p := peer{SSH: append(append([]string{"ssh"}, conn.options...), conn.host)}
		for _, root := range m.config.Projects {
			if slices.Contains(c.Projects, root) {
				p.Projects = append(p.Projects, fmt.Sprintf("%x", sha256.Sum256([]byte(root)))[:24])
			}
		}
		peers[m.name] = p
	}
	if len(peers) < 2 && failed != nil {
		return 125, failed
	}
	data, err := json.Marshal(peers)
	if err != nil {
		return 125, err
	}
	cmd := exec.CommandContext(ctx, "python3", "-I", "-B", filepath.Join(c.dir, "provisioning/ec2/balance.py"), settings)
	cmd.Stdin = bytes.NewReader(data)
	if err := command(cmd); err != nil {
		return 125, err
	}
	return 0, nil
}

func (c Config) freezeRoute(key string) error {
	dir := filepath.Join(c.dir, "routes")
	if _, err := os.Stat(filepath.Join(c.dir, "steal.json")); os.IsNotExist(err) {
		return nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, key+".collect"), nil, 0600); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, key+".moving")); !os.IsNotExist(err) {
		return errors.New("batch transfer pending, run rlock ec2 balance first")
	}
	return nil
}
