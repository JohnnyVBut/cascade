package xray

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeXray accepts any config without "BAD" and exits at once if it says "CRASH".
const fakeXray = `#!/bin/sh
for last; do :; done
if [ "$2" = "-test" ]; then
  grep -q BAD "$last" && { echo "invalid field"; exit 1; }
  exit 0
fi
echo "started godebug=$GODEBUG $(cat "$last")"
grep -q CRASH "$last" && exit 1
exec sleep 60
`

func newFake(t *testing.T) *Supervisor {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "xray")
	if err := os.WriteFile(bin, []byte(fakeXray), 0o755); err != nil {
		t.Fatal(err)
	}
	s := NewSupervisor(bin, filepath.Join(dir, "conf"))
	s.minBackoff = 10 * time.Millisecond
	t.Cleanup(s.Stop)
	return s
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func logged(s *Supervisor, text string) func() bool {
	return func() bool { return strings.Contains(strings.Join(s.Logs(), "\n"), text) }
}

func TestSupervisor_ApplyStartsAndStops(t *testing.T) {
	s := newFake(t)
	if err := s.Apply([]byte("one")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "start", logged(s, "started godebug=multipathtcp=0 one"))
	if !s.Status().Running {
		t.Error("not running")
	}
	info, err := os.Stat(s.configPath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("config must be 0600: %v %v", info.Mode(), err)
	}
	s.Stop()
	s.Stop()
	if s.Status().Running {
		t.Error("still running after Stop")
	}
}

func TestSupervisor_RejectedConfigKeepsOldProcess(t *testing.T) {
	s := newFake(t)
	if err := s.Apply([]byte("good")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "start", func() bool { return s.Status().Running })
	pid := s.Status().PID

	err := s.Apply([]byte("BAD"))
	if err == nil || !strings.Contains(err.Error(), "invalid field") {
		t.Fatalf("err = %v, want Xray's message", err)
	}
	if s.Status().PID != pid {
		t.Error("process was restarted")
	}
	if got, _ := os.ReadFile(s.configPath()); string(got) != "good" {
		t.Errorf("installed config = %q", got)
	}
}

func TestSupervisor_StartsPreviousConfigWhenNewOneIsRejected(t *testing.T) {
	s := newFake(t)
	if err := s.Apply([]byte("previous")); err != nil {
		t.Fatal(err)
	}
	s.Stop()
	if err := s.Apply([]byte("BAD")); err == nil {
		t.Fatal("bad config accepted")
	}
	waitFor(t, "previous config", func() bool { return s.Status().Running })
}

func TestSupervisor_RestartsAfterCrash(t *testing.T) {
	s := newFake(t)
	if err := s.Apply([]byte("CRASH")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "restarts", func() bool { return s.Status().Restarts >= 2 })
	if s.Status().LastError == "" {
		t.Error("no error recorded")
	}
}

func TestSupervisor_StatusChecksPorts(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	s := newFake(t)
	if !s.Status(port).Ports[port] {
		t.Error("open port reported closed")
	}
	l.Close()
	if s.Status(port).Ports[port] {
		t.Error("closed port reported open")
	}
}

func TestSupervisor_WaitForPortsWaitsForALatePort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	opened := make(chan net.Listener, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		late, _ := net.Listen("tcp", addr)
		opened <- late
	}()

	s := newFake(t)
	s.WaitForPorts(5*time.Second, port)
	if !s.Status(port).Ports[port] {
		t.Error("returned before the port opened")
	}
	if late := <-opened; late != nil {
		late.Close()
	}
}

func TestService_ClientsAndLinksRunIndependently(t *testing.T) {
	initDB(t) // the link start hook reads the stored links
	bin := filepath.Join(t.TempDir(), "xray")
	if err := os.WriteFile(bin, []byte(fakeXray), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XRAY_BIN", bin)
	data := t.TempDir()
	Init(data)
	t.Cleanup(Shutdown)

	if err := Tunnels().Apply([]byte("link")); err != nil {
		t.Fatal(err)
	}
	if err := Get().Apply([]byte("clients-1")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "both", func() bool { return Get().Status().Running && Tunnels().Status().Running })
	linkPID, clientPID := Tunnels().Status().PID, Get().Status().PID

	// What adding a client does.
	if err := Get().Apply([]byte("clients-2")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "client restart", func() bool {
		st := Get().Status()
		return st.Running && st.PID != clientPID
	})
	if got := Tunnels().Status().PID; got != linkPID {
		t.Errorf("link process was restarted: %d -> %d", linkPID, got)
	}
	for dir, want := range map[string]string{"xray": "clients-2", "xray-links": "link"} {
		if got, _ := os.ReadFile(filepath.Join(data, dir, "config.json")); string(got) != want {
			t.Errorf("%s config = %q, want %q", dir, got, want)
		}
	}

	Shutdown()
	if Get().Status().Running || Tunnels().Status().Running {
		t.Error("still running after Shutdown")
	}
}

func TestSupervisor_StopWaitsForTheStartHook(t *testing.T) {
	s := newFake(t)
	started, finished := make(chan struct{}), false
	s.onStart = func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond)
		finished = true
	}
	if err := s.Apply([]byte("one")); err != nil {
		t.Fatal(err)
	}
	<-started
	s.Stop()
	if !finished {
		t.Error("Stop returned while the start hook was still running")
	}
}
