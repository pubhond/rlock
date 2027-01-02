package ec2

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pubhond/rlock/provisioning"
	ec2scripts "github.com/pubhond/rlock/provisioning/ec2"
)

const (
	idleLimit     = 10 * time.Minute
	selfStop      = 40 * time.Minute
	largestScript = 16384
	limitScript   = `cat >/usr/local/sbin/rlock-limit <<'EOF'
#!/bin/bash
left=$(( (%d - $(date +%%s)) / 60 ))
exec shutdown -h "+$(( left > 0 ? left : 0 ))"
EOF
chmod 755 /usr/local/sbin/rlock-limit
cat >/etc/systemd/system/rlock-limit.service <<'EOF'
[Unit]
After=systemd-logind.service
[Service]
Type=oneshot
ExecStart=/usr/local/sbin/rlock-limit
[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now rlock-limit`
)

var (
	publicKey   = regexp.MustCompile(`^ssh-ed25519 [a-zA-Z0-9+/=]+`)
	commentLine = regexp.MustCompile(`(?m)^[ \t]*# .*\n`)
	otherArch   = map[string]*regexp.Regexp{
		archX86: regexp.MustCompile(`(?ms)^[ \t]*aarch64\)\n.*?;;\n`),
		archARM: regexp.MustCompile(`(?ms)^[ \t]*x86_64\)\n.*?;;\n`),
	}
	indent = regexp.MustCompile(`(?m)^(?:    )+`)
)

type BootOptions struct {
	Key   string
	Arch  string
	Fresh bool
	Slots int
	Until time.Time
}

func UserData(o BootOptions) ([]byte, error) {
	key := publicKey.FindString(o.Key)
	if rest := strings.TrimPrefix(o.Key, key); key == "" || rest != "" && !strings.HasPrefix(rest, " ") && !strings.HasPrefix(rest, "\n") {
		return nil, errors.New("expected an Ed25519 public key")
	}
	other := otherArch[o.Arch]
	if other == nil {
		return nil, fmt.Errorf("unknown machine type %q", o.Arch)
	}
	fresh := "no"
	if o.Fresh {
		fresh = "yes"
	}
	script := ec2scripts.Bootstrap
	for _, part := range []struct{ name, value string }{
		{"WATCH", tabs(ec2scripts.Watch)},
		{"WORKER", tabs(ec2scripts.Worker)},
		{"TOOLS", ec2scripts.Tools},
		{"BROWSERS", provisioning.Browsers},
		{"KEY", key},
		{"FRESH", fresh},
		{"SLOTS", strconv.Itoa(o.Slots)},
		{"IDLE", strconv.Itoa(int(selfStop.Seconds()))},
		{"LIMIT", fmt.Sprintf(limitScript, o.Until.Unix())},
	} {
		script = strings.ReplaceAll(script, "@"+part.name+"@", part.value)
	}
	var b bytes.Buffer
	w, err := gzip.NewWriterLevel(&b, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write([]byte(commentLine.ReplaceAllString(other.ReplaceAllString(script, ""), ""))); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	if b.Len() > largestScript {
		return nil, fmt.Errorf("the start script has %d bytes, and EC2 takes %d", b.Len(), largestScript)
	}
	return b.Bytes(), nil
}

func tabs(code string) string {
	return indent.ReplaceAllStringFunc(code, func(spaces string) string { return strings.Repeat("\t", len(spaces)/4) })
}
