package joblog

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	eventsFile = "events.log"
	eventsMax  = 1 << 20
)

type Event struct {
	At   time.Time `json:"at"`
	PID  int       `json:"pid,omitempty"`
	Who  string    `json:"who"`
	Text string    `json:"text"`
}

func Say(dir string, e Event) error {
	e.At = time.Now()
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, eventsFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if info, err := f.Stat(); err == nil && info.Size()+int64(len(line)) >= eventsMax {
		if err := f.Truncate(0); err != nil {
			return err
		}
	}
	_, err = f.Write(append(line, '\n'))
	return err
}

func (f *Follower) events() {
	file, err := os.Open(filepath.Join(f.Dir, eventsFile))
	if err != nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return
	}
	if info.Size() < f.said {
		f.said = 0
	}
	if _, err := file.Seek(f.said, io.SeekStart); err != nil {
		return
	}
	for r := bufio.NewReader(file); ; {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		f.said += int64(len(line))
		var e Event
		if json.Unmarshal(line, &e) != nil || f.PID != 0 && e.PID != f.PID {
			continue
		}
		if e.PID != 0 {
			e.Who += fmt.Sprintf(" %d", e.PID)
		}
		label := "[rlock]"
		if f.Color {
			label = "\x1b[1m" + label + reset
		}
		f.print(label, e.Who+"  "+strings.Join(strings.Fields(e.Text), " "))
	}
}
