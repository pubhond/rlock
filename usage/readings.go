package usage

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	readingAge  = time.Minute
	freeReading = "free "
)

func DriveFile(home string) string {
	return filepath.Join(home, ".cache", "rlock", "windows-free")
}

func ReadDrive(path string) (int64, error) {
	reading, err := fresh(path)
	if err != nil {
		return 0, err
	}
	return parseFree(reading)
}

func SaveReadings(from io.Reader, home string) error {
	if err := os.MkdirAll(filepath.Dir(DriveFile(home)), 0o700); err != nil {
		return err
	}
	lines := bufio.NewScanner(from)
	for lines.Scan() {
		if err := saveReading(lines.Text(), home); err != nil {
			return err
		}
	}
	return lines.Err()
}

func saveReading(line, home string) error {
	if amount, ok := strings.CutPrefix(line, freeReading); ok {
		free, err := parseFree(amount)
		if err != nil {
			return nil
		}
		return replace(DriveFile(home), strconv.FormatInt(free, 10))
	}
	celsius, err := parseCelsius(line)
	if err != nil {
		return nil
	}
	return replace(TemperatureFile(home), strconv.Itoa(celsius))
}

func replace(path, reading string) error {
	if err := os.WriteFile(path+".tmp", []byte(reading), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func fresh(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if time.Since(info.ModTime()) > readingAge {
		return "", fmt.Errorf("the last reading in %s is too old", path)
	}
	data, err := os.ReadFile(path)
	return string(data), err
}

func parseFree(s string) (int64, error) {
	free, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, err
	}
	if free < 0 {
		return 0, fmt.Errorf("%d bytes is not an amount of free space", free)
	}
	return free, nil
}
