// Package download fetches files over HTTP so that they end up complete or not at all.
package download

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const partSuffix = ".part"

var validSum = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Item is one file to fetch. Size and SHA256 are optional.
type Item struct {
	URL    string `json:"url"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// ReadList reads lines of the form: URL [name] [sha256=...] [size=...].
func ReadList(r io.Reader) ([]Item, error) {
	var items []Item
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, 1<<20)
	for n := 1; lines.Scan(); n++ {
		fields := strings.Fields(lines.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		it := Item{URL: fields[0]}
		for _, f := range fields[1:] {
			key, value, setting := strings.Cut(f, "=")
			var err error
			switch {
			case setting && key == "sha256":
				it.SHA256 = strings.ToLower(value)
			case setting && key == "size":
				it.Size, err = strconv.ParseInt(value, 10, 64)
			case it.Name == "":
				it.Name = f
			default:
				err = fmt.Errorf("unexpected %q", f)
			}
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
		}
		items = append(items, it)
	}
	return items, lines.Err()
}

// Check fills in missing names and refuses anything that could end up outside the folder.
func Check(items []Item) error {
	if len(items) == 0 {
		return errors.New("nothing to download")
	}
	seen := map[string]bool{}
	for i := range items {
		it := &items[i]
		u, err := url.Parse(it.URL)
		if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
			return fmt.Errorf("%s: only http and https addresses work", shown(it.URL))
		}
		if it.Name == "" {
			it.Name = path.Base(u.Path)
		}
		switch {
		case !filepath.IsLocal(it.Name) || filepath.Clean(it.Name) != it.Name || it.Name == ".":
			return fmt.Errorf("%s: %q is not a usable file name, so give one", shown(it.URL), it.Name)
		case strings.ContainsFunc(it.Name, unicode.IsControl):
			return fmt.Errorf("%s: %q has a line break or another control character in it", shown(it.URL), it.Name)
		case strings.HasSuffix(it.Name, partSuffix) || path.Base(it.Name) == recordName:
			return fmt.Errorf("the name %q is reserved", it.Name)
		case it.SHA256 != "" && !validSum.MatchString(it.SHA256):
			return fmt.Errorf("%s: sha256 must be 64 hexadecimal digits", it.Name)
		case it.Size < 0:
			return fmt.Errorf("%s: size must not be negative", it.Name)
		case seen[it.Name]:
			return fmt.Errorf("two downloads are both called %q", it.Name)
		}
		seen[it.Name] = true
	}
	return nil
}

// shown leaves out what may be secret in an address: the query and any password.
func shown(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return "address"
	}
	u.RawQuery, u.User, u.Fragment = "", nil, ""
	return u.String()
}

// ParseRate reads a speed such as 700k or 1.5m, in bytes per second. Empty means no limit.
func ParseRate(text string) (int64, error) {
	if text == "" {
		return 0, nil
	}
	number, unit := strings.ToLower(text), 1.0
	for suffix, size := range map[string]float64{"k": 1000, "m": 1000 * 1000} {
		if rest, ok := strings.CutSuffix(number, suffix); ok {
			number, unit = rest, size
			break
		}
	}
	n, err := strconv.ParseFloat(number, 64)
	if err != nil || n*unit < 1000 || n > 1e12 {
		return 0, fmt.Errorf("%q is not a speed such as 700k or 1.5m (bytes per second, at least 1k)", text)
	}
	return int64(n * unit), nil
}

// Record is a line of the list that a folder keeps of its complete files.
type Record struct {
	SHA256, Name, URL string
	Size              int64
}

// Records reads that list. A folder without one has no records.
func Records(dir string) []Record {
	data, err := os.ReadFile(filepath.Join(dir, recordName))
	if err != nil {
		return nil
	}
	return records(data)
}

func records(data []byte) []Record {
	var all []Record
	for line := range strings.Lines(string(data)) {
		f := strings.SplitN(strings.TrimSpace(line), "  ", 4)
		if len(f) != 4 {
			continue
		}
		size, err := strconv.ParseInt(f[1], 10, 64)
		if err == nil {
			all = append(all, Record{SHA256: f[0], Size: size, Name: f[2], URL: f[3]})
		}
	}
	return all
}

// Address is the part of a URL that is safe to show and to keep.
func (it Item) Address() string { return shown(it.URL) }
