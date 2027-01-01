package remote

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	defaultTail  = 100
	defaultPage  = 32 << 10
	largestPage  = 128 << 10
	streamJoined = "combined"
	fromTail     = -1
)

var logFiles = map[string]string{streamJoined: "log", "stdout": "stdout", "stderr": "stderr"}

// LogPage is a part of a log. The offsets count bytes in the file, so passing
// NextByteOffset back continues exactly where this page ends.
type LogPage struct {
	JobID          string `json:"job_id"`
	Host           string `json:"host,omitempty"`
	Stream         string `json:"stream"`
	Content        string `json:"content"`
	ByteOffset     int64  `json:"byte_offset"`
	NextByteOffset int64  `json:"next_byte_offset"`
	TotalBytes     int64  `json:"total_bytes"`
	Truncated      bool   `json:"truncated"`
	JobStatus      string `json:"job_status"`
}

func readLog(dir, id, stream string, offset, tail, most int64) (LogPage, error) {
	name, ok := logFiles[stream]
	if !ok || offset < fromTail || tail < 1 || most < 1 || most > largestPage {
		return LogPage{}, errors.New("invalid log request")
	}
	// The status comes first: if it says the job is over, the log is complete.
	s, err := loadJob(dir)
	if err != nil {
		return LogPage{}, err
	}
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return LogPage{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return LogPage{}, err
	}
	total := info.Size()
	start := min(offset, total)
	if offset == fromTail {
		start = max(0, total-most)
	}
	data := make([]byte, min(most, total-start))
	n, err := f.ReadAt(data, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return LogPage{}, err
	}
	data = data[:n]
	if offset == fromTail {
		skip := lastLines(data, tail)
		if skip == 0 && start > 0 {
			skip = brokenStart(data)
		}
		data, start = data[skip:], start+int64(skip)
	}
	if start+int64(len(data)) < total || !s.over() {
		data = wholeRunes(data)
	}
	next := start + int64(len(data))
	return LogPage{
		JobID: id, Stream: stream, Content: string(data), ByteOffset: start, NextByteOffset: next, TotalBytes: total,
		Truncated: next < total || offset == fromTail && start > 0, JobStatus: s.Status,
	}, nil
}

func lastLines(data []byte, n int64) int {
	end := len(data)
	if end > 0 && data[end-1] == '\n' {
		end--
	}
	for ; n > 0; n-- {
		end = bytes.LastIndexByte(data[:end], '\n')
		if end < 0 {
			return 0
		}
	}
	return end + 1
}

func brokenStart(data []byte) int {
	for i := 0; i < len(data) && i < utf8.UTFMax; i++ {
		if utf8.RuneStart(data[i]) {
			return i
		}
	}
	return 0
}

// wholeRunes leaves a character that is cut off at the end to the next page. A
// page too small for one character keeps the bytes, so that reading goes on.
func wholeRunes(data []byte) []byte {
	for i := len(data) - 1; i > 0 && i >= len(data)-utf8.UTFMax; i-- {
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:]) {
				return data[:i]
			}
			break
		}
	}
	return data
}

// collapse keeps what a terminal would show of lines that redraw themselves.
func collapse(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		lines[i] = line[strings.LastIndexByte(line, '\r')+1:]
	}
	return strings.Join(lines, "\n")
}
