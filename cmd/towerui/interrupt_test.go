package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain is towerui itself for a test that runs the test binary as the command.
func TestMain(m *testing.M) {
	if os.Getenv("TOWERUI_TEST_MAIN") != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Ctrl-C reaches the terminal's foreground process group, and a read in local mode is in a group of its
// own: check itself ends the reads under way, a hung one included, before it exits.
func TestCheckInterruptedLeavesNoReadBehind(t *testing.T) {
	dir := t.TempDir()
	conf, pids := filepath.Join(dir, "config.toml"), filepath.Join(dir, "pids")
	if err := os.WriteFile(conf, []byte("mode = \"local\"\n[password]\nenabled = true\nhash = '"+testHash(t)+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"zpool", "zfs", "virsh"} { // each hangs, in a child of its own
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nsleep 60 &\necho $$ $! >>'"+pids+"'\nwait\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Args[0], "check", "--config", conf)
	cmd.Env = append(os.Environ(), "TOWERUI_TEST_MAIN=1", "PATH="+dir+":"+os.Getenv("PATH"), "TOWERUI_COOKIE_SECRET="+strings.Repeat("ab", 32))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // the terminal's foreground group
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	hung := func() []string {
		b, _ := os.ReadFile(pids)
		return strings.Fields(string(b))
	}
	wait := func(what string, cond func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("still waiting for %s after 5 s", what)
			}
		}
	}
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		for _, p := range hung() {
			if n, err := strconv.Atoi(p); err == nil {
				syscall.Kill(n, syscall.SIGKILL)
			}
		}
	})
	wait("the reads to hang", func() bool { return len(hung()) == 10 }) // zpool list and status, zfs list and get, virsh list
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Errorf("an interrupted check exits 0, having printed %q", out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("check did not end on SIGINT")
	}
	wait("the hung reads to end", func() bool {
		for _, p := range hung() {
			if b, err := os.ReadFile("/proc/" + p + "/stat"); err == nil && !strings.Contains(string(b), ") Z ") {
				return false
			}
		}
		return true
	})
}
