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

const (
	archX86 = "x86_64"
	archARM = "arm64"
)

var (
	accountID = regexp.MustCompile(`^[0-9]{12}$`)
	graviton  = regexp.MustCompile(`^(a1|[a-z]+[0-9]+g[a-z]*)\.`)
)

type Images map[string]string

func (i *Images) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*i = Images{archX86: one}
		return nil
	}
	return json.Unmarshal(data, (*map[string]string)(i))
}

func Arch(kind string) string {
	if graviton.MatchString(kind) {
		return archARM
	}
	return archX86
}

type Settings struct {
	Profile  string   `json:"profile"`
	Account  string   `json:"account"`
	Region   string   `json:"region"`
	AMI      Images   `json:"ami"`
	VPC      string   `json:"vpc"`
	Types    []string `json:"types"`
	Slots    int      `json:"slots"`
	Idle     int      `json:"idle_minutes"`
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
	case s.Profile == "" || s.Region == "" || len(s.AMI) == 0 || s.VPC == "":
		err = errors.New("profile, region, ami and vpc are needed")
	case len(s.Types) == 0:
		err = errors.New("types must name at least one instance type")
	case s.Slots < 1 || s.Slots > 32:
		err = errors.New("slots must be from 1 to 32")
	case s.Idle != 0 && (s.Idle < 5 || s.Idle > 30):
		err = errors.New("idle_minutes must be from 5 to 30")
	}
	for arch, image := range s.AMI {
		if arch != archX86 && arch != archARM || image == "" {
			err = errors.Join(err, fmt.Errorf("ami takes an image for %s and %s, not %q: %q", archX86, archARM, arch, image))
		}
	}
	for _, kind := range s.Types {
		if s.AMI[Arch(kind)] == "" {
			err = errors.Join(err, fmt.Errorf("%s needs an image for %s in ami", kind, Arch(kind)))
		}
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
