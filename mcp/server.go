package mcp

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/pubhond/rlock/ext"
)

const (
	maxMessage = 1 << 20
	maxCalls   = 16
	eofGrace   = 5 * time.Second

	codeParse    = -32700
	codeRequest  = -32600
	codeMethod   = -32601
	codeParams   = -32602
	codeBusy     = -32000
	instructions = "Runs commands in containers on the remote GPU worker through rlock. submit_job returns a job_id at once unless detach is false; follow it with get_job_status and get_job_logs. Pass idempotency_key when a submission might be repeated."
)

var (
	protocols  = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}
	errDropped = errors.New("request cancelled by the client")
	errClosed  = errors.New("the client closed the connection")
)

type request struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type server struct {
	cli   cli
	tools []tool
	calls sync.WaitGroup

	mu     sync.Mutex
	active map[string]context.CancelCauseFunc

	outMu  sync.Mutex
	out    io.Writer
	outErr error
	stop   context.CancelCauseFunc
}

type message struct {
	data []byte
	long bool
}

// Options leaves out the tools of what is off on this machine.
type Options struct {
	GPU bool
	// Extensions are the extensions that are on. Their tools are added.
	Extensions []*ext.Loaded
}

func (o Options) tools() []tool {
	all := slices.Clone(tools)
	if !o.GPU {
		all = slices.DeleteFunc(all, func(t tool) bool { return t.Name == "gpu_status" })
	}
	return append(all, extensionTools(o.Extensions)...)
}

// Serve answers MCP requests, one JSON message per line, until in ends or ctx is
// cancelled. It returns nil when in ends. Nothing but MCP messages goes to out.
func Serve(ctx context.Context, in io.Reader, out io.Writer, on Options) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	s := &server{cli: cli{exe: exe}, tools: on.tools(), active: map[string]context.CancelCauseFunc{}, out: out, stop: stop}
	messages, failed := make(chan message), make(chan error, 1)
	go func() {
		failed <- read(ctx, in, messages)
		close(messages)
	}()
	for {
		select {
		case <-ctx.Done():
			s.calls.Wait()
			return context.Cause(ctx)
		case m, ok := <-messages:
			if ok {
				s.receive(ctx, m)
				continue
			}
			s.drain(stop)
			return cmp.Or(s.writeError(), <-failed)
		}
	}
}

func (s *server) drain(stop context.CancelCauseFunc) {
	timer := time.AfterFunc(eofGrace, func() { stop(errClosed) })
	defer timer.Stop()
	s.calls.Wait()
}

func read(ctx context.Context, in io.Reader, to chan<- message) error {
	r := bufio.NewReaderSize(in, 64<<10)
	var m message
	for {
		part, err := r.ReadSlice('\n')
		if m.long = m.long || len(m.data)+len(part) > maxMessage; m.long {
			m.data = nil
		} else {
			m.data = append(m.data, part...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if m.data = bytes.TrimSpace(m.data); m.long || len(m.data) > 0 {
			select {
			case to <- m:
			case <-ctx.Done():
				return nil
			}
		}
		m = message{}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (s *server) receive(ctx context.Context, m message) {
	switch {
	case m.long:
		s.write(failure(nil, codeRequest, fmt.Sprintf("message is over %d bytes", maxMessage)))
	case !json.Valid(m.data):
		s.write(failure(nil, codeParse, "invalid JSON"))
	case m.data[0] == '[':
		s.batch(ctx, m.data)
	default:
		s.handle(ctx, m.data, func(r *response) {
			if r != nil {
				s.write(r)
			}
		})
	}
}

func (s *server) batch(ctx context.Context, data []byte) {
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil || len(items) == 0 {
		s.write(failure(nil, codeRequest, "invalid batch"))
		return
	}
	var (
		mu      sync.Mutex
		replies []*response
		left    sync.WaitGroup
	)
	left.Add(len(items))
	for _, item := range items {
		s.handle(ctx, item, func(r *response) {
			defer left.Done()
			if r != nil {
				mu.Lock()
				defer mu.Unlock()
				replies = append(replies, r)
			}
		})
	}
	s.calls.Go(func() {
		left.Wait()
		if len(replies) > 0 {
			s.write(replies)
		}
	})
}

func (s *server) handle(ctx context.Context, data []byte, reply func(*response)) {
	var req request
	if err := json.Unmarshal(data, &req); err != nil || req.Version != "2.0" || req.Method == "" {
		reply(failure(validRequestID(req.ID), codeRequest, "invalid request"))
		return
	}
	if req.ID == nil {
		s.notified(req)
		reply(nil)
		return
	}
	if validRequestID(req.ID) == nil {
		reply(failure(nil, codeRequest, "the request id must be a string or a number"))
		return
	}
	switch req.Method {
	case "initialize":
		reply(success(req.ID, initialize(req.Params)))
	case "ping":
		reply(success(req.ID, struct{}{}))
	case "tools/list":
		reply(success(req.ID, map[string]any{"tools": s.tools}))
	case "tools/call":
		s.call(ctx, req, reply)
	default:
		reply(failure(req.ID, codeMethod, "method not found"))
	}
}

func initialize(params json.RawMessage) any {
	var p struct {
		Version string `json:"protocolVersion"`
	}
	json.Unmarshal(params, &p)
	if !slices.Contains(protocols, p.Version) {
		p.Version = protocols[0]
	}
	return map[string]any{
		"protocolVersion": p.Version,
		"capabilities":    map[string]any{"tools": struct{}{}},
		"serverInfo":      map[string]string{"name": "rlock", "version": "1.0.0"},
		"instructions":    instructions,
	}
}

func (s *server) notified(req request) {
	if req.Method != "notifications/cancelled" {
		return
	}
	var p struct {
		ID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(req.Params, &p) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.active[string(p.ID)]; cancel != nil {
		cancel(errDropped)
	}
}

func (s *server) call(ctx context.Context, req request, reply func(*response)) {
	var p struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		reply(failure(req.ID, codeParams, "invalid tools/call parameters"))
		return
	}
	at := slices.IndexFunc(s.tools, func(t tool) bool { return t.Name == p.Name })
	if at < 0 {
		reply(failure(req.ID, codeParams, "unknown tool"))
		return
	}
	id := string(req.ID)
	s.mu.Lock()
	_, repeated := s.active[id]
	busy := len(s.active) >= maxCalls
	if repeated || busy {
		s.mu.Unlock()
		if repeated {
			reply(failure(req.ID, codeRequest, "a request with this id is still running"))
		} else {
			reply(failure(req.ID, codeBusy, fmt.Sprintf("%d tool calls are already running", maxCalls)))
		}
		return
	}
	ctx, cancel := context.WithCancelCause(ctx)
	s.active[id] = cancel
	s.mu.Unlock()
	s.calls.Go(func() {
		defer cancel(nil)
		result, err := s.tools[at].run(ctx, s.cli, p.Args)
		s.mu.Lock()
		delete(s.active, id)
		s.mu.Unlock()
		if errors.Is(err, errDropped) {
			reply(nil)
			return
		}
		reply(success(req.ID, toolResult(result, s.tools[at].limit, err)))
	})
}

func validRequestID(id json.RawMessage) json.RawMessage {
	if len(id) > 0 && (id[0] == '"' || id[0] == '-' || id[0] >= '0' && id[0] <= '9') {
		return id
	}
	return nil
}

func success(id json.RawMessage, result any) *response {
	return &response{Version: "2.0", ID: id, Result: result}
}

func failure(id json.RawMessage, code int, text string) *response {
	return &response{Version: "2.0", ID: id, Error: &rpcError{code, text}}
}

func (s *server) write(v any) {
	data, err := encode(v)
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.outErr != nil {
		return
	}
	if err == nil {
		_, err = s.out.Write(append(data, '\n'))
	}
	if err != nil {
		s.outErr = err
		s.stop(err)
	}
}

func (s *server) writeError() error {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return s.outErr
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n"), err
}
