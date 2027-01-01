package joblog

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	RelayCommand = "relay-output"

	copyLimit      = 64 << 20
	relayGrace     = 500 * time.Millisecond
	copyFailedExit = 3
)

var errCopy = errors.New("not all output could be copied")

type copyFile interface {
	io.Writer
	Truncate(size int64) error
}

func Relay() int {
	copyErr, err := forward(os.Stdin, os.Stdout, os.NewFile(3, "copy"), copyLimit)
	switch {
	case err != nil:
		return 1
	case copyErr != nil:
		return copyFailedExit
	}
	return 0
}

func forward(in io.Reader, out io.Writer, file copyFile, limit int) (copyErr, err error) {
	buf := make([]byte, chunk)
	written := 0
	for {
		n, readErr := in.Read(buf)
		if n > 0 {
			if copyErr == nil && written > 0 && written+n > limit {
				copyErr, written = file.Truncate(0), 0
			}
			if copyErr == nil {
				_, copyErr = file.Write(buf[:n])
				written += n
			}
			if _, err := out.Write(buf[:n]); err != nil {
				return copyErr, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return copyErr, nil
		}
		if readErr != nil {
			return copyErr, readErr
		}
	}
}

func split(stream **os.File, file *os.File, broken func()) (func() error, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	original := *stream
	relay := exec.Command(exe, RelayCommand)
	relay.Stdin, relay.Stdout, relay.ExtraFiles = r, original, []*os.File{file}
	relay.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := relay.Start(); err != nil {
		w.Close()
		return nil, err
	}
	*stream = w
	done := make(chan int, 1)
	go func() {
		relay.Wait()
		code := relay.ProcessState.ExitCode()
		if code != 0 && code != copyFailedExit {
			broken()
		}
		done <- code
	}()
	return func() error {
		*stream = original
		w.Close()
		select {
		case code := <-done:
			if code == copyFailedExit {
				return errCopy
			}
		case <-time.After(relayGrace):
		}
		return nil
	}, nil
}
