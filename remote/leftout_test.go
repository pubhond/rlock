package remote_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/remote"
)

func TestCredentialFilesAreLeftOut(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		file string
		sent bool
	}{
		"git login":                {file: ".git-credentials"},
		"Python index login":       {file: ".pypirc"},
		"keyring":                  {file: ".gnupg/private-keys-v1.d/a"},
		"cluster login":            {file: ".kube/config"},
		"model hub token":          {file: ".huggingface/token"},
		"credentials file":         {file: "deep/.credentials.json"},
		"vault token":              {file: ".vault-token"},
		"old registry login":       {file: ".dockercfg"},
		"registry secret":          {file: ".dockerconfigjson"},
		"cloud login":              {file: "application_default_credentials.json"},
		"ECDSA key":                {file: "keys/id_ecdsa"},
		"DSA key":                  {file: "id_dsa"},
		"key on a token":           {file: "id_ed25519_sk"},
		"other key on a token":     {file: "id_ecdsa_sk"},
		"database login":           {file: ".pgpass"},
		"registry login":           {file: ".docker/config.json"},
		"registry login below":     {file: "ci/.Docker/Config.json"},
		"other letters":            {file: "ID_ECDSA"},
		"environment file":         {file: ".env"},
		"other Docker file":        {file: ".docker/daemon.json", sent: true},
		"another config.json":      {file: "web/config.json", sent: true},
		"public half of a key":     {file: "id_ecdsa.pub", sent: true},
		"example environment file": {file: ".env.example", sent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, dst := t.TempDir(), t.TempDir()
			put(t, root, map[string]string{tc.file: "x"})
			if out, err := exec.CommandContext(t.Context(), "git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
				t.Fatalf("git: %s %v", out, err)
			}
			project := remote.Project{Include: []string{tc.file}}
			if err := project.Snapshot(t.Context(), root, dst); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(filepath.Join(dst, tc.file)); (err == nil) != tc.sent {
				t.Errorf("in the checkout: %v, want it sent: %v", err, tc.sent)
			}
		})
	}
}

func TestCredentialFilesAreNoInputs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		folder, file string
		sent         bool
	}{
		"cluster login":            {file: ".kube/config"},
		"registry login":           {file: ".docker/config.json"},
		"Docker folder itself":     {folder: ".docker", file: "config.json"},
		"cluster folder itself":    {folder: ".kube", file: "config"},
		"wheel":                    {folder: "wheels", file: "a.whl", sent: true},
		"file named as the folder": {folder: ".docker", file: "daemon.json", sent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src, dst := filepath.Join(t.TempDir(), tc.folder), t.TempDir()
			put(t, src, map[string]string{tc.file: "x"})
			err := remote.CopyInputs(src, dst)
			if (err == nil) != tc.sent {
				t.Errorf("err = %v, want it sent: %v", err, tc.sent)
			}
			if _, err := os.Lstat(filepath.Join(dst, tc.file)); (err == nil) != tc.sent {
				t.Errorf("copied: %v, want it sent: %v", err, tc.sent)
			}
		})
	}
}

func TestCredentialFoldersAreNoInputs(t *testing.T) {
	base := t.TempDir()
	put(t, base, map[string]string{".aws/sso/cache/token.json": "x", ".kube/config": "x", "wheels/a.whl": "x"})
	for link, target := range map[string]string{"plain": ".kube", "sso": ".aws/sso", "packages": "wheels"} {
		if err := os.Symlink(target, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		cwd, dir string
		sent     bool
	}{
		"below a credential folder":  {dir: base + "/.aws/sso/cache"},
		"link":                       {dir: base + "/plain/"},
		"through a link":             {dir: base + "/sso/cache"},
		"the current folder":         {cwd: ".kube", dir: "."},
		"link to an ordinary folder": {dir: base + "/packages/", sent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(filepath.Join(base, tc.cwd))
			if err := remote.CopyInputs(tc.dir, t.TempDir()); (err == nil) != tc.sent {
				t.Errorf("err = %v, want it sent: %v", err, tc.sent)
			}
		})
	}
}
