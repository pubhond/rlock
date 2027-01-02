package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestTokenEnvPrecedence(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "rl")
	t.Setenv("HF_TOKEN", "hf")
	got, err := Token("huggingface")
	if err != nil || got != "rl" {
		t.Fatalf("Token = %q, %v, want rl", got, err)
	}
}

func TestTokenHFEnvFallback(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "hf")
	got, err := Token("huggingface")
	if err != nil || got != "hf" {
		t.Fatalf("Token = %q, %v, want hf", got, err)
	}
}

func TestTokenFromFile(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	if err := SetToken("huggingface", "hf-tok"); err != nil {
		t.Fatal(err)
	}
	if err := SetToken("other", "other-tok"); err != nil {
		t.Fatal(err)
	}
	for provider, want := range map[string]string{"huggingface": "hf-tok", "other": "other-tok"} {
		got, err := Token(provider)
		if err != nil || got != want {
			t.Errorf("Token(%q) = %q, %v, want %q", provider, got, err, want)
		}
	}
}

func TestTokenUnset(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	for _, provider := range []string{"huggingface", "missing"} {
		got, err := Token(provider)
		if err != nil || got != "" {
			t.Errorf("Token(%q) = %q, %v, want \"\" with no error", provider, got, err)
		}
	}
}

func TestSetTokenPreservesOthers(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RLOCK_CONFIG_DIR", dir)
	if err := SetToken("a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := SetToken("b", "2"); err != nil {
		t.Fatal(err)
	}
	if err := SetToken("a", "updated"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["a"] != "updated" || got["b"] != "2" || len(got) != 2 {
		t.Errorf("tokens = %v, want a=updated and b=2 only", got)
	}
}

func TestSetTokenMode0600(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RLOCK_CONFIG_DIR", dir)
	if err := SetToken("a", "1"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestSetTokenRemovesOnEmpty(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	if err := SetToken("a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := SetToken("a", ""); err != nil {
		t.Fatal(err)
	}
	got, err := Token("a")
	if err != nil || got != "" {
		t.Errorf("Token(a) = %q, %v, want \"\" after removal", got, err)
	}
}

func TestSetTokenRefusesEmptyProvider(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	if err := SetToken("", "x"); err == nil {
		t.Error("SetToken accepted an empty provider")
	}
}

func TestRedact(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	if err := SetToken("huggingface", "secret-hf"); err != nil {
		t.Fatal(err)
	}
	if err := SetToken("other", "secret-other"); err != nil {
		t.Fatal(err)
	}
	got := Redact("token is secret-hf and secret-other")
	if got != "token is [REDACTED] and [REDACTED]" {
		t.Errorf("Redact = %q", got)
	}
}

func TestRedactLongerTokenFirst(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	if err := SetToken("short", "abc"); err != nil {
		t.Fatal(err)
	}
	if err := SetToken("long", "abcdef"); err != nil {
		t.Fatal(err)
	}
	if got := Redact("abcdef"); got != "[REDACTED]" {
		t.Errorf("Redact = %q, want [REDACTED]", got)
	}
}

func TestRedactNoTokens(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	if got := Redact("nothing secret"); got != "nothing secret" {
		t.Errorf("Redact = %q, want the input unchanged", got)
	}
	if got := Redact(""); got != "" {
		t.Errorf("Redact(\"\") = %q, want \"\"", got)
	}
}

func TestRedactEnvTokens(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	t.Setenv("RLOCK_HF_TOKEN", "env-rlock")
	t.Setenv("HF_TOKEN", "env-hf")
	if got := Redact("use env-rlock and env-hf"); got != "use [REDACTED] and [REDACTED]" {
		t.Errorf("Redact = %q", got)
	}
}

func TestRedactCorruptFileStillRedactsEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RLOCK_CONFIG_DIR", dir)
	t.Setenv("RLOCK_HF_TOKEN", "env-secret")
	t.Setenv("HF_TOKEN", "")
	if err := os.WriteFile(filepath.Join(dir, "tokens.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Redact("token env-secret"); got != "token [REDACTED]" {
		t.Errorf("Redact = %q, want the environment token redacted", got)
	}
}

func TestTokenFileFromRLOCKConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RLOCK_CONFIG", filepath.Join(dir, "config.json"))
	t.Setenv("RLOCK_CONFIG_DIR", "")
	t.Setenv("RLOCK_HF_TOKEN", "")
	t.Setenv("HF_TOKEN", "")
	if err := SetToken("huggingface", "tok"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tokens.json")); err != nil {
		t.Errorf("tokens.json is not beside the config: %v", err)
	}
	if got, err := Token("huggingface"); err != nil || got != "tok" {
		t.Errorf("Token = %q, %v, want tok", got, err)
	}
}

func TestSetTokenConcurrentPreservesAll(t *testing.T) {
	t.Setenv("RLOCK_CONFIG_DIR", t.TempDir())
	const n = 40
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = SetToken(fmt.Sprintf("p%d", i), fmt.Sprintf("v%d", i))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("SetToken(%d): %v", i, err)
		}
	}
	tokens, err := readTokens()
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != n {
		t.Fatalf("tokens has %d entries, want %d (a save lost one): %v", len(tokens), n, tokens)
	}
	for i := range n {
		if tokens[fmt.Sprintf("p%d", i)] != fmt.Sprintf("v%d", i) {
			t.Errorf("token p%d lost or wrong: %v", i, tokens)
		}
	}
}
