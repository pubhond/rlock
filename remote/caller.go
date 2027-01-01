package remote

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const (
	beatEvery     = 10 * time.Second
	callerSilence = 90 * time.Second
	callerGrace   = 30 * time.Second
	graceChecks   = 10
)

type Caller struct {
	File    string
	Silence time.Duration
	Grace   time.Duration
}

func (c Caller) Attend(in io.Reader) (<-chan struct{}, error) {
	f, err := os.OpenFile(c.File, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		f.Close()
		return nil, err
	}
	heard := make(chan struct{}, 1)
	go func() {
		defer close(heard)
		buf := make([]byte, 64)
		for {
			if _, err := in.Read(buf); err != nil {
				return
			}
			select {
			case heard <- struct{}{}:
			default:
			}
		}
	}()
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		defer f.Close()
		for {
			select {
			case _, ok := <-heard:
				if !ok {
					return
				}
			case <-time.After(c.Silence):
				return
			}
		}
	}()
	return gone, nil
}

func (c Caller) Left(done <-chan struct{}) bool {
	tick := time.NewTicker(c.Grace / graceChecks)
	defer tick.Stop()
	for missed := 0; missed < graceChecks; {
		select {
		case <-done:
			return false
		case <-tick.C:
		}
		missed++
		if c.attended() {
			missed = 0
		}
	}
	return true
}

func (c Caller) attended() bool {
	f, err := os.Open(c.File)
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil
}

func callerOf(dir string) Caller {
	return Caller{File: filepath.Join(dir, "caller"), Silence: callerSilence, Grace: callerGrace}
}

func keepInTouch(cmd *exec.Cmd) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(beatEvery)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if _, err := in.Write([]byte{'\n'}); err != nil {
					return
				}
			}
		}
	}()
	return cmd.Wait()
}
