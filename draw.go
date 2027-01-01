package main

import (
	"bytes"
	"cmp"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/pubhond/rlock/draw"
	"github.com/pubhond/rlock/history"
	"github.com/pubhond/rlock/lock"
	"github.com/pubhond/rlock/match"
)

func drawCmd(args []string) int {
	fs := flag.NewFlagSet("draw", flag.ContinueOnError)
	output := fs.String("o", "", "write the page to this file and do not open it")
	if code, ok := parse(fs, args, 0); !ok {
		return code
	}
	if err := drawJobs(*output); err != nil {
		fmt.Fprintln(os.Stderr, "[rlock]", err)
		return 1
	}
	return 0
}

func drawJobs(output string) error {
	cfg, err := match.Load(match.GlobalPath(), "")
	if err != nil {
		return err
	}
	kinds, err := draw.NewKinds(cfg.Draw)
	if err != nil {
		return fmt.Errorf("%s: %w", match.GlobalPath(), err)
	}
	runs, err := everyRun()
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		fmt.Println("no runs recorded yet")
		return nil
	}
	file, err := filepath.Abs(cmp.Or(output, filepath.Join(lock.DefaultRoot(), "draw.html")))
	if err != nil {
		return err
	}
	var page bytes.Buffer
	if err := draw.Page(&page, draw.Biggest(runs, kinds)); err != nil {
		return err
	}
	if err := os.WriteFile(file, page.Bytes(), 0o600); err != nil {
		return err
	}
	fmt.Println(file)
	if output != "" {
		return nil
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	if err := exec.Command(opener, file).Run(); err != nil {
		return fmt.Errorf("could not open the page, so open it yourself: %w", err)
	}
	return nil
}

func everyRun() ([]history.Run, error) {
	store := historyStore()
	runs, err := store.Since(time.Time{})
	if err != nil {
		return nil, err
	}
	dirs, err := filepath.Glob(filepath.Join(store.Dir, "ec2", "*"))
	if err != nil {
		return nil, err
	}
	for _, dir := range dirs {
		more, err := history.Store{Dir: dir}.Since(time.Time{})
		if err != nil {
			return nil, err
		}
		runs = append(runs, more...)
	}
	return runs, nil
}
