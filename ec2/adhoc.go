package ec2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

var ErrNoWorker = errors.New("no EC2 worker is up. Only the user starts one, with rlock ec2 up")

var accountID = regexp.MustCompile(`^[0-9]{12}$`)

type Settings struct {
	Profile  string   `json:"profile"`
	Account  string   `json:"account"`
	Region   string   `json:"region"`
	AMI      string   `json:"ami"`
	VPC      string   `json:"vpc"`
	Types    []string `json:"types"`
	Slots    int      `json:"slots"`
	Projects []string `json:"projects"`
}

type Adhoc struct {
	Launched time.Time `json:"launched"`
	Until    time.Time `json:"until"`
}

func LoadSettings(global string) (Settings, error) {
	path := settingsPath(global)
	var s Settings
	data, err := os.ReadFile(path)
	if err != nil {
		return s, fmt.Errorf("rlock ec2 up needs a private %s: %w", path, err)
	}
	if err := strictJSON(data, &s); err != nil {
		return s, fmt.Errorf("invalid %s: %w", path, err)
	}
	switch {
	case !accountID.MatchString(s.Account):
		err = errors.New("account must have 12 digits")
	case s.Profile == "" || s.Region == "" || s.AMI == "" || s.VPC == "":
		err = errors.New("profile, region, ami and vpc are needed")
	case len(s.Types) == 0:
		err = errors.New("types must name at least one instance type")
	case s.Slots < 1 || s.Slots > 32:
		err = errors.New("slots must be from 1 to 32")
	}
	if err != nil {
		return s, fmt.Errorf("invalid %s: %w", path, err)
	}
	return s, nil
}

func settingsPath(global string) string {
	return filepath.Join(filepath.Dir(global), "ec2-adhoc.json")
}

func strictJSON(data []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the settings")
	}
	return nil
}
