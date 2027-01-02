package mcp_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/pubhond/rlock/ext"
	"github.com/pubhond/rlock/ext/exttest"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/mcp"
)

// withExtension is a server with the example extension switched on.
func withExtension(t *testing.T) *session {
	t.Helper()
	globalConfig, _ := exttest.Install(t, "../examples/extensions/hello", `{"extensions":{"hello":{"on":true,"greeting":"Good day"}}}`)
	cfg, err := match.Load(globalConfig, "")
	if err != nil {
		t.Fatal(err)
	}
	set := ext.Load(cfg, globalConfig, nil, ext.Host{}, ext.Taken{Tools: mcp.ToolNames()})
	if len(set.Enabled()) != 1 {
		t.Fatalf("extensions = %+v", set.Problems)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, stop := context.WithCancel(t.Context())
	s := &session{t: t, in: inW, lines: bufio.NewReader(outR), done: make(chan error, 1), stop: stop}
	go func() {
		s.done <- mcp.Serve(ctx, inR, outW, mcp.Options{Extensions: set.Enabled()})
		outW.Close()
	}()
	t.Cleanup(func() {
		stop()
		inW.Close()
		go io.Copy(io.Discard, outR)
	})
	return s
}

func TestToolOfAnExtension(t *testing.T) {
	s := withExtension(t)
	s.send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var got struct {
		Result struct {
			Tools []struct {
				Name        string
				Annotations map[string]bool
			}
		}
	}
	s.receive(&got)
	found := false
	for _, tool := range got.Result.Tools {
		if tool.Name == "hello_say" {
			found = true
			if tool.Annotations["readOnlyHint"] || !tool.Annotations["idempotentHint"] || tool.Annotations["destructiveHint"] {
				t.Errorf("annotations = %v", tool.Annotations)
			}
		}
	}
	if !found {
		t.Fatalf("no hello_say among %d tools", len(got.Result.Tools))
	}
	r := s.call("hello_say", `{"name":"Ada"}`)
	if r.Result.IsError || r.Result.Structured["greeting"] != "Good day, Ada!" {
		t.Errorf("hello_say = %+v", r.Result)
	}
	// What the program says when it fails reaches the agent as an error, and the server goes on.
	r = s.call("hello_say", `{"name":"<b>"}`)
	if !r.Result.IsError || !strings.Contains(r.text(), "letters, digits") {
		t.Errorf("a bad name = %+v", r.Result)
	}
	if r := s.call("hello_say", `{"name":"Grace"}`); r.Result.IsError {
		t.Errorf("after an error = %+v", r.Result)
	}
}

// A tool of an extension never takes the place of one of the core.
func TestExtensionCannotTakeAToolOfTheCore(t *testing.T) {
	globalConfig, folder := exttest.Install(t, "../examples/extensions/hello", `{"extensions":{"hello":true}}`)
	rewrite(t, folder+"/extension.json", "hello_say", "submit_job")
	cfg, _ := match.Load(globalConfig, "")
	set := ext.Load(cfg, globalConfig, nil, ext.Host{}, ext.Taken{Tools: mcp.ToolNames()})
	if len(set.Enabled()) != 0 || len(set.Problems) != 1 || !strings.Contains(set.Problems[0].Text, "submit_job") {
		t.Errorf("set = %+v, %+v", set.Enabled(), set.Problems)
	}
}

func rewrite(t *testing.T, file, old, new string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(data), old, new)), 0o755); err != nil {
		t.Fatal(err)
	}
}
