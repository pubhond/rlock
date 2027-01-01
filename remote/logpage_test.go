package remote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func logOf(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "log"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, metaFile), JobStatus{Status: stateSucceeded}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReadLog(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		log                string
		offset, tail, most int64
		want               string
		start              int64
		truncated          bool
	}{
		"all of it":                    {log: "a\nb\n", offset: fromTail, tail: 5, most: 100, want: "a\nb\n"},
		"last lines":                   {log: "a\nb\nc\n", offset: fromTail, tail: 2, most: 100, want: "b\nc\n", start: 2, truncated: true},
		"last line without an end":     {log: "a\nb", offset: fromTail, tail: 1, most: 100, want: "b", start: 2, truncated: true},
		"one endless line":             {log: strings.Repeat("x", 50), offset: fromTail, tail: 9, most: 10, want: strings.Repeat("x", 10), start: 40, truncated: true},
		"tail starts in a character":   {log: "aé€", offset: fromTail, tail: 9, most: 4, want: "€", start: 3, truncated: true},
		"first page":                   {log: "abcdef", tail: 1, most: 4, want: "abcd", truncated: true},
		"last page":                    {log: "abcdef", offset: 4, tail: 1, most: 4, want: "ef", start: 4},
		"page ends in a character":     {log: "ab€", tail: 1, most: 4, want: "ab", truncated: true},
		"beyond the end":               {log: "abc", offset: 99, tail: 1, most: 4, start: 3},
		"nothing there":                {offset: fromTail, tail: 1, most: 4},
		"empty lines count as lines":   {log: "a\n\n\n", offset: fromTail, tail: 2, most: 100, want: "\n\n", start: 2, truncated: true},
		"page smaller than characters": {log: "€", tail: 1, most: 1, want: "\xe2", truncated: true},
	} {
		page, err := readLog(logOf(t, tc.log), "id", streamJoined, tc.offset, tc.tail, tc.most)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if page.Content != tc.want || page.ByteOffset != tc.start || page.Truncated != tc.truncated || page.NextByteOffset != tc.start+int64(len(tc.want)) || page.TotalBytes != int64(len(tc.log)) {
			t.Errorf("%s = %+v", name, page)
		}
	}
}

func TestPagesAddUpToTheLog(t *testing.T) {
	t.Parallel()
	log := strings.Repeat("é€ 😀 step\n", 40)
	dir := logOf(t, log)
	for most := int64(4); most < 20; most++ {
		var got strings.Builder
		for offset := int64(0); offset < int64(len(log)); {
			page, err := readLog(dir, "id", streamJoined, offset, 1, most)
			if err != nil || page.NextByteOffset <= offset {
				t.Fatalf("page = %+v, err %v", page, err)
			}
			got.WriteString(page.Content)
			offset = page.NextByteOffset
		}
		if got.String() != log {
			t.Errorf("pages of %d bytes do not add up", most)
		}
	}
}

func TestReadLogRefusesOtherFiles(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{"request", "../log", ""} {
		if _, err := readLog(logOf(t, "x"), "id", stream, 0, 1, 10); err == nil {
			t.Errorf("read %q", stream)
		}
	}
}

func TestCollapse(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"start\n10%\r50%\r100%\ndone\n": "start\n100%\ndone\n",
		"windows\r\nline\r\n":           "windows\nline\n",
		"10%\r50%\r":                    "50%",
		"":                              "",
	} {
		if got := collapse(text); got != want {
			t.Errorf("collapse(%q) = %q, want %q", text, got, want)
		}
	}
}
