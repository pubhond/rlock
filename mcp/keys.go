package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pubhond/rlock/lock"
)

const (
	keysDir   = ".mcp-keys"
	keepKeys  = 7 * 24 * time.Hour
	lockEvery = 100 * time.Millisecond
)

type keyRecord struct {
	Request string `json:"request"`
	JobID   string `json:"job_id,omitempty"`
	Host    string `json:"host,omitempty"`
}

type keyFile struct {
	file *os.File
}

func (s submission) fingerprint() (string, error) {
	data, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return digest(data), nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func openKey(ctx context.Context, key string) (*keyFile, error) {
	dir := filepath.Join(lock.DefaultRoot(), keysDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	forgetKeys(dir)
	path := filepath.Join(dir, digest([]byte(key)))
	for {
		k, err := tryKey(path)
		if k != nil || err != nil {
			return k, err
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(lockEvery):
		}
	}
}

func tryKey(path string) (*keyFile, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		var held, named os.FileInfo
		if held, err = f.Stat(); err == nil {
			if named, err = os.Stat(path); err == nil && os.SameFile(held, named) {
				return &keyFile{f}, nil
			}
		}
	}
	f.Close()
	if err == nil || errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) || errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return nil, err
}

func forgetKeys(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err != nil || !info.Mode().IsRegular() || time.Since(info.ModTime()) < keepKeys {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if k, _ := tryKey(path); k != nil {
			if info, err := k.file.Stat(); err == nil && time.Since(info.ModTime()) >= keepKeys {
				os.Remove(path)
			}
			k.close()
		}
	}
}

func (k *keyFile) read() (*keyRecord, error) {
	data, err := io.ReadAll(io.NewSectionReader(k.file, 0, maxOutput))
	if err != nil || len(data) == 0 {
		return nil, err
	}
	var rec keyRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("unreadable record %s: %w", k.file.Name(), err)
	}
	return &rec, nil
}

func (k *keyFile) write(rec keyRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := k.file.WriteAt(data, 0); err != nil {
		return err
	}
	return k.file.Truncate(int64(len(data)))
}

func (k *keyFile) clear() error {
	return k.file.Truncate(0)
}

func (k *keyFile) close() {
	k.file.Close()
}
