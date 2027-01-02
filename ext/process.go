package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/lock"
)

const (
	// answerLimit is the most that a tool or a request of the dashboard may print.
	answerLimit = 1 << 20
	errorLimit  = 2 << 10
	stopGrace   = 5 * time.Second
)

// process is a third-party extension: a program that is started for each call
// and ends with it, so that one that crashes or hangs is one failed call.
type process struct{ l *Loaded }

// StateDir is the folder that an extension keeps its own files in.
func StateDir(name string) string {
	return filepath.Join(lock.DefaultRoot(), "extensions", name)
}

func (p process) command(ctx context.Context, dir string, args ...string) (*exec.Cmd, error) {
	state := StateDir(p.l.Name)
	if err := os.MkdirAll(state, 0o700); err != nil {
		return nil, err
	}
	settings, err := json.Marshal(p.l.Settings)
	if err != nil {
		return nil, err
	}
	if p.l.Settings == nil {
		settings = []byte("{}")
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(p.l.Dir, filepath.FromSlash(p.l.Run)), args...)
	cmd.Dir = dir
	if dir == "" {
		cmd.Dir = state
	}
	cmd.Env = append(os.Environ(),
		"RLOCK_EXT_API="+strconv.Itoa(API),
		"RLOCK_EXT_NAME="+p.l.Name,
		"RLOCK_EXT_DIR="+p.l.Dir,
		"RLOCK_EXT_STATE="+state,
		"RLOCK_EXT_SETTINGS="+string(settings),
		"RLOCK_BIN="+self,
	)
	return cmd, nil
}

// apart puts the program in a process group of its own, so that everything it
// started ends with it.
func apart(cmd *exec.Cmd, sig syscall.Signal) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, sig) }
	cmd.WaitDelay = stopGrace
}

// Command gives the program the terminal. It stays in the group of rlock, so
// that Ctrl-C reaches it. A signal that only rlock gets is passed on, so that
// whoever stops rlock stops the program.
func (p process) Command(ctx context.Context, args []string) int {
	cwd, _ := os.Getwd()
	cmd, err := p.command(context.WithoutCancel(ctx), cwd, append([]string{"command"}, args...)...)
	if err == nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGHUP)
		defer signal.Stop(signals)
		if err = cmd.Start(); err == nil {
			done := make(chan struct{})
			go func() {
				for {
					select {
					case s := <-signals:
						cmd.Process.Signal(s)
					case <-done:
						return
					}
				}
			}()
			err = cmd.Wait()
			close(done)
		}
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		if code := exit.ExitCode(); code >= 0 {
			return code
		}
		return 130
	}
	fmt.Fprintf(os.Stderr, "[rlock] the extension %s could not be started: %v\n", p.l.Name, err)
	return 127
}

// ask starts the program for one call, gives it in on standard input and
// returns what it printed. Too much on standard output fails the call. Of
// standard error only the beginning is kept, for the message of a failure.
func (p process) ask(ctx context.Context, in []byte, args ...string) ([]byte, error) {
	cmd, err := p.command(ctx, "", args...)
	if err != nil {
		return nil, err
	}
	apart(cmd, syscall.SIGKILL)
	out, said := capped{limit: answerLimit}, capped{limit: errorLimit}
	// One that prints too much is stopped at once, and not when its time is up.
	out.stop = func() { cmd.Cancel() }
	cmd.Stdin = bytes.NewReader(in)
	err = run(cmd, &out, &said)
	switch {
	case out.over:
		return nil, fmt.Errorf("the extension %s printed more than %d bytes", p.l.Name, answerLimit)
	case ctx.Err() != nil:
		return nil, fmt.Errorf("the extension %s did not answer in time", p.l.Name)
	case err != nil:
		return nil, fmt.Errorf("the extension %s failed: %s", p.l.Name, cmpOr(said.text(), err.Error()))
	}
	return out.kept.Bytes(), nil
}

// run starts a program that is in a group of its own, waits for it, and then
// ends what is left of the group. The pipes are made here: those of exec would
// wait for anything that the program started and that still holds them.
func run(cmd *exec.Cmd, out, said *capped) error {
	var ours []*os.File
	var ends []func()
	finish := func() {
		for _, w := range ours {
			w.Close()
		}
		ours = nil
		for _, end := range ends {
			end()
		}
		ends = nil
	}
	defer finish()
	pipe := func(to *capped) (*os.File, error) {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		done := make(chan struct{})
		go func() {
			io.Copy(to, r)
			close(done)
		}()
		ours = append(ours, w)
		ends = append(ends, func() {
			// Something that left the group may still hold the pipe. It is not waited for.
			select {
			case <-done:
			case <-time.After(stopGrace):
			}
			r.Close()
			<-done
		})
		return w, nil
	}
	if out != nil {
		w, err := pipe(out)
		if err != nil {
			return err
		}
		cmd.Stdout = w
	}
	if said != nil {
		w, err := pipe(said)
		if err != nil {
			return err
		}
		cmd.Stderr = w
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	// Whatever the program started in its group ends with it.
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	finish()
	return err
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// capped keeps the first bytes and drops what comes after them, so that the
// program is never held up by what it prints. stop is called once at the limit.
// The buffer is a field and not embedded: io.Copy would else fill it directly.
type capped struct {
	kept  bytes.Buffer
	limit int
	over  bool
	stop  func()
}

func (c *capped) Write(b []byte) (int, error) {
	room := c.limit - c.kept.Len()
	if len(b) > room {
		c.kept.Write(b[:room])
		if !c.over && c.stop != nil {
			c.stop()
		}
		c.over = true
		return len(b), nil
	}
	return c.kept.Write(b)
}

func (c *capped) text() string { return strings.TrimSpace(c.kept.String()) }

func (p process) Tool(ctx context.Context, name string, arguments json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(arguments)) == 0 {
		arguments = json.RawMessage("{}")
	}
	out, err := p.ask(ctx, arguments, "tool", name)
	if err != nil {
		return nil, err
	}
	if !json.Valid(out) {
		return nil, fmt.Errorf("the extension %s did not print JSON", p.l.Name)
	}
	return json.RawMessage(out), nil
}

func (p process) Serve(ctx context.Context, r Request) Response {
	body := json.RawMessage(bytes.TrimSpace(r.Body))
	if len(body) > 0 && !json.Valid(body) {
		return Response{Status: http.StatusBadRequest, Error: "the body has to be JSON"}
	}
	in, err := json.Marshal(struct {
		Request
		Body json.RawMessage `json:"body,omitempty"`
	}{r, body})
	if err != nil {
		return Response{Status: http.StatusBadRequest, Error: err.Error()}
	}
	out, err := p.ask(ctx, in, "http")
	if err != nil {
		return Response{Status: http.StatusBadGateway, Error: err.Error()}
	}
	var answer Response
	if err := json.Unmarshal(out, &answer); err != nil {
		return Response{Status: http.StatusBadGateway, Error: fmt.Sprintf("the extension %s did not print an answer: %v", p.l.Name, err)}
	}
	if answer.Status == 0 {
		answer.Status = http.StatusOK
	}
	if answer.Status < 400 && len(answer.Body) == 0 {
		answer.Body = json.RawMessage("null")
	}
	return answer
}

// Background runs the program until ctx ends. It is asked to stop, and stopped
// when it does not.
func (p process) Background(ctx context.Context) error {
	args := []string{"background"}
	if b := p.l.Manifest.Background; b != nil {
		args = append(args, b.Args...)
	}
	cmd, err := p.command(ctx, "", args...)
	if err != nil {
		return err
	}
	apart(cmd, syscall.SIGTERM)
	// A dashboard that is killed cannot stop it, so the system does where it can.
	endWithParent(cmd.SysProcAttr)
	said := capped{limit: errorLimit}
	// Linux ends the program with the thread that started it, so that thread is kept for it.
	ended := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		ended <- run(cmd, nil, &said)
	}()
	err = <-ended
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s", cmpOr(said.text(), err.Error()))
	}
	return errors.New("it ended by itself")
}
