package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	etcDir  = "/etc/platter"
	varDir  = "/var/lib/platter"
	logPath = "/var/log/platter.log"
	binPath = "/usr/local/bin/platter"
)

// Step is one change to the system. What the confirm window shows and what
// runs both come from the same Step, so they cannot drift apart.
type Step struct {
	argv  []string
	stdin string // never shown or logged: passwords go here
	path  string // write a file instead of running something
	data  string
	mode  os.FileMode
	was   *string // what has to be in the file before the plan starts
	fn    func() error
	note  string // how a fn is described
	soft  bool   // carry on if it fails
	slow  bool   // goes through every file, which can take many hours
	limit time.Duration
}

func cmd(argv ...string) Step  { return Step{argv: argv} }
func try(argv ...string) Step  { return Step{argv: argv, soft: true} }
func slow(argv ...string) Step { return Step{argv: argv, slow: true} }
func file(path, data string, mode os.FileMode) Step {
	return Step{path: path, data: data, mode: mode}
}
func do(note string, fn func() error) Step { return Step{note: note, fn: fn} }

func (s Step) String() string {
	switch {
	case s.path != "":
		return "write " + s.path
	case s.fn != nil:
		return "# " + s.note
	}
	var o []string
	for _, a := range s.argv {
		if a == "" || strings.ContainsAny(a, " \t'\"$\\*?;&|<>()") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		o = append(o, a)
	}
	return strings.Join(o, " ")
}

func show(plan []Step) (o []string) {
	for _, s := range plan {
		o = append(o, s.String())
	}
	return
}

// read runs a command that only looks at the system.
func read(argv ...string) ([]byte, error) { return runCmd(25*time.Second, "", argv) }

// said is an error in the words of the command itself.
type said struct {
	text string
	err  error
}

func (s *said) Error() string { return s.text }
func (s *said) Unwrap() error { return s.err }

func runCmd(limit time.Duration, stdin string, argv []string) ([]byte, error) {
	ctx, stop := context.WithTimeout(context.Background(), limit)
	defer stop()
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.WaitDelay = 2 * time.Second
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so a dropped connection does not take it along
	c.Env = append(os.Environ(), "LC_ALL=C.UTF-8", "DEBIAN_FRONTEND=noninteractive")
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Start(); err != nil {
		return nil, err
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	var err error
	select {
	case err = <-ended:
	case <-time.After(limit + 5*time.Second):
		// Stuck inside the kernel, where not even a kill gets through. That
		// happens when a pool has lost its disks.
		return nil, fmt.Errorf("%s does not answer", argv[0])
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("gave up after %s", limit)
	}
	if err != nil {
		if m := strings.TrimSpace(errb.String()); m != "" {
			err = &said{m, err}
		} else if m := strings.TrimSpace(out.String()); m != "" {
			err = &said{m, err}
		}
	}
	return out.Bytes(), err
}

func logLine(f string, v ...any) {
	h, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer h.Close()
	fmt.Fprintf(h, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(f, v...))
}

type stepError struct {
	step Step
	err  error
	done []Step
	left []Step
}

func (e *stepError) Error() string { return e.step.String() + ": " + e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

// byBoot is set in `platter boot` and `platter shutdown`. They skip the lock:
// a change that holds it may be starting Samba, which systemd keeps waiting
// until these are finished.
var byBoot bool

// runPlan is swapped out in tests.
var runPlan = func(plan []Step) error {
	if !byBoot {
		unlock, err := lock("ops")
		if err != nil {
			return err
		}
		defer unlock()
	}
	for _, s := range plan {
		if s.was != nil && readRaw(s.path) != *s.was {
			return errors.New("Somebody else changed the settings since this was put together, so nothing was done. Have a look at how it is now and try again.")
		}
	}
	return runSteps(plan)
}

// runSteps carries a plan out without waiting for anybody else.
func runSteps(plan []Step) error {
	for i, s := range plan {
		var err error
		switch {
		case s.fn != nil:
			err = s.fn()
		case s.path != "":
			err = writeFile(s.path, []byte(s.data), s.mode)
		default:
			limit := 20 * time.Minute
			if s.slow {
				limit = 48 * time.Hour
			} else if s.limit > 0 {
				limit = s.limit
			}
			_, err = runCmd(limit, s.stdin, s.argv)
		}
		if err != nil {
			if s.soft {
				logLine("skip  %s  (%s)", s, oneLine(err.Error()))
				continue
			}
			logLine("FAIL  %s  (%s)", s, oneLine(err.Error()))
			return &stepError{s, err, plan[:i], plan[i+1:]}
		}
		logLine("ok    %s", s)
	}
	return nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// writeFile replaces a file in one go, so a crash never leaves half of one.
func writeFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	t := path + ".platter-tmp"
	h, err := os.OpenFile(t, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = h.Write(data)
	if e := h.Chmod(mode); err == nil {
		err = e
	}
	if e := h.Sync(); err == nil {
		err = e
	}
	if e := h.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(t)
		return err
	}
	if err := os.Rename(t, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync() // or the new name may not be on the disk yet
		d.Close()
	}
	return nil
}

// lock keeps two copies of Platter, or the app and a timer, apart.
func lock(name string) (func(), error) {
	os.MkdirAll("/run/platter", 0700)
	h, err := os.OpenFile("/run/platter/"+name+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	end := time.Now().Add(30 * time.Second)
	for syscall.Flock(int(h.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if time.Now().After(end) {
			h.Close()
			return nil, errors.New("another copy of Platter is busy, try again in a moment")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return func() { h.Close() }, nil
}

func loadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func saveJSON(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(b, '\n'), mode)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
func readStr(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// nowFn is the clock, so tests can set it.
var nowFn = time.Now

func ownerOf(path string) int {
	var st syscall.Stat_t
	if syscall.Stat(path, &st) != nil {
		return -1
	}
	return int(st.Uid)
}
