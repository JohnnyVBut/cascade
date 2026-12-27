package xray

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	logLines    = 200
	stopTimeout = 5 * time.Second
	testTimeout = 20 * time.Second
	maxBackoff  = 30 * time.Second
	stableAfter = time.Minute // a run this long resets the backoff
)

// Supervisor keeps one Xray process running with the applied config.
type Supervisor struct {
	name       string // tells the processes apart in the Cascade log
	bin        string
	dir        string
	minBackoff time.Duration

	// onStart runs after every start of the process, restarts included. Its
	// context ends with that process, and Stop waits for it to return.
	onStart func(context.Context)

	op sync.Mutex // serialises Apply and Stop

	mu       sync.Mutex // guards the fields below
	cancel   context.CancelFunc
	done     chan struct{}
	pid      int
	restarts int
	lastErr  string
	logs     []string
}

// NewSupervisor returns a supervisor for the binary bin that keeps its
// config.json in dir.
func NewSupervisor(bin, dir string) *Supervisor {
	return &Supervisor{name: "xray", bin: bin, dir: dir, minBackoff: time.Second}
}

func (s *Supervisor) configPath() string { return filepath.Join(s.dir, "config.json") }

// Apply tests the config with Xray and, only if it passes, installs it and
// (re)starts the process. A rejected config leaves the running one untouched;
// if nothing is running yet, the previously installed config is started.
func (s *Supervisor) Apply(config []byte) error {
	s.op.Lock()
	defer s.op.Unlock()

	if err := s.install(config); err != nil {
		s.setError(err.Error())
		if _, statErr := os.Stat(s.configPath()); statErr == nil && !s.running() {
			s.start()
		}
		return err
	}
	s.stop()
	s.setError("")
	s.start()
	return nil
}

func (s *Supervisor) install(config []byte) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("xray dir: %w", err)
	}
	// The .json suffix matters: Xray picks the config format by extension.
	tmp := filepath.Join(s.dir, "config.new.json")
	if err := os.WriteFile(tmp, config, 0o600); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	defer os.Remove(tmp)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, s.bin, "run", "-test", "-config", tmp).CombinedOutput()
	if err != nil {
		return fmt.Errorf("xray rejected the config: %s", lastLines(string(out), 3, err))
	}
	return os.Rename(tmp, s.configPath())
}

// Stop terminates the process and waits for it. Safe to call repeatedly.
func (s *Supervisor) Stop() {
	s.op.Lock()
	defer s.op.Unlock()
	s.stop()
}

func (s *Supervisor) start() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.mu.Lock()
	s.cancel, s.done = cancel, done
	s.mu.Unlock()
	go s.run(ctx, done)
}

func (s *Supervisor) stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// run starts the process and restarts it with growing delays until ctx ends.
func (s *Supervisor) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	// Pdeathsig fires when the creating thread exits, so keep the thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	backoff := s.minBackoff
	for ctx.Err() == nil {
		started := time.Now()
		err := s.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= stableAfter {
			backoff = s.minBackoff
		}
		msg := "xray exited"
		if err != nil {
			msg = "xray exited: " + err.Error()
		}
		log.Printf("%s: %s; restarting in %s", s.name, msg, backoff)
		s.mu.Lock()
		s.lastErr = msg
		s.restarts++
		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (s *Supervisor) runOnce(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, s.bin, "run", "-config", s.configPath())
	// Go enables MPTCP on listeners by default; keep it off (CVE-2026-98432).
	cmd.Env = append(os.Environ(), "GODEBUG=multipathtcp=0")
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopTimeout
	setDeathSignal(cmd)

	r, w := io.Pipe()
	cmd.Stdout, cmd.Stderr = w, w
	read := make(chan struct{})
	go func() {
		defer close(read)
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			s.appendLog(sc.Text())
		}
		io.Copy(io.Discard, r) //nolint:errcheck // never block the child on an oversized line
	}()
	defer func() { w.Close(); <-read }()

	if err := cmd.Start(); err != nil {
		return err
	}
	s.setPID(cmd.Process.Pid)
	defer s.setPID(0)
	if s.onStart == nil {
		return cmd.Wait()
	}
	hookCtx, endHook := context.WithCancel(ctx)
	hookDone := make(chan struct{})
	go func() {
		defer close(hookDone)
		s.onStart(hookCtx)
	}()
	err := cmd.Wait()
	endHook()
	<-hookDone
	return err
}

func (s *Supervisor) appendLog(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, line)
	if len(s.logs) > logLines {
		s.logs = s.logs[len(s.logs)-logLines:]
	}
}

func (s *Supervisor) setPID(pid int) {
	s.mu.Lock()
	s.pid = pid
	s.mu.Unlock()
}

func (s *Supervisor) setError(msg string) {
	s.mu.Lock()
	s.lastErr = msg
	s.mu.Unlock()
}

func (s *Supervisor) running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancel != nil
}

// Logs returns the most recent output lines of the process.
func (s *Supervisor) Logs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.logs...)
}

// Status is the process state shown to the administrator.
type Status struct {
	Running   bool         `json:"running"`
	PID       int          `json:"pid"`
	Restarts  int          `json:"restarts"`
	LastError string       `json:"lastError"`
	Ports     map[int]bool `json:"ports"` // port → accepts connections
}

// Status reports the process state and whether each of ports accepts
// connections: a live process alone does not prove that the entry works.
func (s *Supervisor) Status(ports ...int) Status {
	s.mu.Lock()
	st := Status{Running: s.pid != 0, PID: s.pid, Restarts: s.restarts, LastError: s.lastErr}
	s.mu.Unlock()
	st.Ports = map[int]bool{}
	for _, p := range ports {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)), time.Second)
		st.Ports[p] = err == nil
		if err == nil {
			conn.Close()
		}
	}
	return st
}

// WaitForPorts waits until all ports accept connections or timeout passes.
func (s *Supervisor) WaitForPorts(timeout time.Duration, ports ...int) {
	for deadline := time.Now().Add(timeout); ; {
		open := 0
		for _, ok := range s.Status(ports...).Ports {
			if ok {
				open++
			}
		}
		if open == len(ports) || time.Now().After(deadline) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func lastLines(out string, n int, fallback error) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return fallback.Error()
	}
	return strings.Join(lines[max(0, len(lines)-n):], "; ")
}
