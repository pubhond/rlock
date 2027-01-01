package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pubhond/rlock/ec2"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
	"github.com/pubhond/rlock/service"
)

const (
	cleanupLabel = "dev.rlock.ec2-cleanup"
	usualHours   = 6
	addressURL   = "https://checkip.amazonaws.com"
)

type cleanupAgent struct{}

func (cleanupAgent) Install() error {
	bin, err := installedBinary()
	if err != nil {
		return err
	}
	return service.InstallJob(cleanupJob(bin))
}

func (cleanupAgent) Remove() error { return service.RemoveJob(cleanupLabel) }

func cleanupJob(bin string) service.Job {
	env := map[string]string{}
	for _, k := range []string{"PATH", "RLOCK_CONFIG", "RLOCK_DIR", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	return service.Job{Label: cleanupLabel, Args: []string{bin, "ec2", "tidy"}, Interval: time.Minute, Log: filepath.Join(lock.DefaultRoot(), "ec2-cleanup.log"), Env: env}
}

type workerNews struct{}

func (workerNews) Write(p []byte) (int, error) {
	say(0, "EC2 worker", strings.TrimPrefix(string(p), "[rlock] "))
	return len(p), nil
}

func notify(text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := exec.CommandContext(ctx, "osascript", "-e", "on run argv", "-e", `display notification (item 1 of argv) with title "rlock"`, "-e", "end run", text).Run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[rlock] could not show the notification %q: %v\n", text, err)
	}
}

func publicAddress(ctx context.Context) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addressURL, nil)
	if err != nil {
		return netip.Addr{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return netip.Addr{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return netip.Addr{}, fmt.Errorf("%s answered %s", addressURL, resp.Status)
	}
	address, err := netip.ParseAddr(strings.TrimSpace(string(text)))
	if err != nil || !address.Is4() {
		return netip.Addr{}, errors.New("the answer is not an IPv4 address")
	}
	return address, nil
}

func ec2Cmd(args []string) (code int, handled bool) {
	if len(args) == 0 {
		return 0, false
	}
	fs := flag.NewFlagSet("ec2 "+args[0], flag.ContinueOnError)
	hours, force := usualHours, false
	switch args[0] {
	case "up":
		fs.IntVar(&hours, "hours", usualHours, "remove the worker after this many hours at the latest (at most 24)")
	case "down":
		fs.BoolVar(&force, "force", false, "cancel the jobs that are still there. Also removes a worker that does not answer")
	case "tidy":
	default:
		return 0, false
	}
	if code, ok := parse(fs, args[1:], 0); !ok {
		return code, true
	}
	if hours < 1 || hours > ec2.LongestHours {
		return misused("ec2 up", "-hours must be from 1 to %d", ec2.LongestHours), true
	}
	if args[0] == "up" && !mayStart("ec2") {
		return exitUsage, true
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	m := ec2.Manager{Global: match.GlobalPath(), Poll: 5 * time.Second, Now: time.Now, Notify: notify, Agent: cleanupAgent{}, Address: publicAddress, Out: io.MultiWriter(os.Stdout, workerNews{})}
	var err error
	switch args[0] {
	case "up":
		if err = m.Up(ctx, hours); err == nil {
			err = sayWhoMoves(ctx)
		}
	case "down":
		err = m.Down(ctx, force)
	case "tidy":
		err = m.Tidy(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return exitUnknown, true
	}
	return 0, true
}
