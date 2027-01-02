package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/pubhond/rlock/match"
)

// tokenFile is the path of the stored tokens file. It honors RLOCK_CONFIG_DIR
// for backward compatibility, and otherwise lives beside the rlock config path.
func tokenFile() string {
	if d := os.Getenv("RLOCK_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "tokens.json")
	}
	return filepath.Join(filepath.Dir(match.GlobalPath()), "tokens.json")
}

// Token returns the stored token for provider. For "huggingface" it checks
// RLOCK_HF_TOKEN then HF_TOKEN first. It returns "" with no error when the
// token is unset.
func Token(provider string) (string, error) {
	if provider == "huggingface" {
		if t := os.Getenv("RLOCK_HF_TOKEN"); t != "" {
			return t, nil
		}
		if t := os.Getenv("HF_TOKEN"); t != "" {
			return t, nil
		}
	}
	tokenMu.Lock()
	defer tokenMu.Unlock()
	tokens, err := readTokens()
	if err != nil {
		return "", err
	}
	return tokens[provider], nil
}

// SetToken writes value for provider into the tokens file, preserving every
// other provider. An empty value removes the provider.
func SetToken(provider, value string) error {
	if provider == "" {
		return errors.New("a token needs a provider")
	}
	tokenMu.Lock()
	defer tokenMu.Unlock()
	// Another process may be saving a token too, so the file is locked before
	// it is read.
	file := tokenFile()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	unlock, err := lockTokenFile(file)
	if err != nil {
		return err
	}
	defer unlock()
	tokens, err := readTokens()
	if err != nil {
		return err
	}
	if value == "" {
		delete(tokens, provider)
	} else {
		tokens[provider] = value
	}
	return writeTokens(tokens)
}

// Redact replaces every currently-stored token value, and the RLOCK_HF_TOKEN
// and HF_TOKEN environment tokens, in s with [REDACTED].
func Redact(s string) string {
	if s == "" {
		return s
	}
	values := envTokens()
	tokens, err := readTokens()
	if err != nil {
		slog.Warn("redact: could not read tokens", "error", err)
	} else {
		for _, token := range tokens {
			if token != "" {
				values = append(values, token)
			}
		}
	}
	// Replace longer tokens first so a shorter one cannot mangle a longer.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	seen := map[string]bool{}
	for _, token := range values {
		if token == "" || seen[token] {
			continue
		}
		seen[token] = true
		s = strings.ReplaceAll(s, token, "[REDACTED]")
	}
	return s
}

// envTokens lists the non-empty Hugging Face tokens from the environment.
func envTokens() []string {
	var values []string
	for _, name := range []string{"RLOCK_HF_TOKEN", "HF_TOKEN"} {
		if t := os.Getenv(name); t != "" {
			values = append(values, t)
		}
	}
	return values
}

// readTokens loads the tokens file, treating a missing or empty file as empty.
func readTokens() (map[string]string, error) {
	data, err := os.ReadFile(tokenFile())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]string{}, nil
	}
	var tokens map[string]string
	if err := json.Unmarshal(data, &tokens); err != nil {
		return nil, fmt.Errorf("reading tokens: %w", err)
	}
	if tokens == nil {
		tokens = map[string]string{}
	}
	return tokens, nil
}

// tokenMu serializes token reads and writes within this process. SetToken also
// locks the file, for other processes.
var tokenMu sync.Mutex

// writeTokens writes the tokens file atomically with mode 0600. The caller must
// hold tokenMu and the file lock since before it read the tokens. A leftover
// temporary file cannot keep a wider mode.
func writeTokens(tokens map[string]string) error {
	file := tokenFile()
	dir := filepath.Dir(file)
	data, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "tokens-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, file)
}

// lockTokenFile takes an exclusive flock on file+".lock" and returns a function
// that releases it.
func lockTokenFile(file string) (func(), error) {
	lock := file + ".lock"
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err == nil {
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if err != syscall.EINTR {
			f.Close()
			return nil, err
		}
	}
}
