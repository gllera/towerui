package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/gllera/towerui/internal/config"
	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
	"github.com/gllera/towerui/internal/web"
)

func TestHashPassword(t *testing.T) {
	var out bytes.Buffer
	if err := hashPassword(strings.NewReader("hunter2\n"), &out, bcrypt.MinCost); err != nil {
		t.Fatal(err)
	}
	h := strings.TrimSpace(out.String())
	if bcrypt.CompareHashAndPassword([]byte(h), []byte("hunter2")) != nil {
		t.Fatalf("hash %q does not match", h)
	}
	if err := hashPassword(strings.NewReader("\n"), &out, bcrypt.MinCost); err == nil {
		t.Fatal("empty password must fail")
	}
}

func TestRunServerDrainsInFlightRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		io.WriteString(w, "finished")
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- runServer(ctx, srv, ln, 10*time.Second) }()

	type result struct {
		body string
		err  error
	}
	resp := make(chan result, 1)
	go func() {
		r, err := http.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			resp <- result{err: err}
			return
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		resp <- result{string(b), err}
	}()

	<-started
	cancel() // shutdown begins while the request is in flight
	select {
	case err := <-served:
		t.Fatalf("runServer returned (%v) before the in-flight request finished", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if r := <-resp; r.err != nil || r.body != "finished" {
		t.Fatalf("in-flight request: body %q err %v", r.body, r.err)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runServer did not return after the request completed")
	}
}

const testSecretHex = "abababababababababababababababababababababababababababababababab"

// testEnv is what a config is parsed with here: HOME a fresh directory, never the real one, and a
// cookie secret.
func testEnv(t *testing.T) (env func(string) string, home string) {
	home = t.TempDir()
	return func(k string) string {
		switch k {
		case "HOME":
			return home
		case "TOWERUI_COOKIE_SECRET":
			return testSecretHex
		}
		return ""
	}, home
}

func testHash(t *testing.T) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte("hunter2"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func parseConfig(t *testing.T, text string, env func(string) string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte(text), env)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// exampleConfig is deploy/config.example.toml as the README installs it: copied, with the hash
// pasted in; edit, when given, changes the text first.
func exampleConfig(t *testing.T, env func(string) string, hash string, edit func(string) string) *config.Config {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "deploy", "config.example.toml"))
	if err != nil {
		t.Fatal(err)
	}
	const placeholder = "PASTE THE OUTPUT OF: towerui hash-password"
	text := string(b)
	if !strings.Contains(text, placeholder) {
		t.Fatalf("the example config no longer holds %q", placeholder)
	}
	text = strings.Replace(text, placeholder, hash, 1)
	if edit != nil {
		text = edit(text)
	}
	return parseConfig(t, text, env)
}

// defaultConfig sets nothing but the password login.
func defaultConfig(t *testing.T, env func(string) string, hash string) *config.Config {
	return parseConfig(t, "[password]\nenabled = true\nhash = \""+hash+"\"\n", env)
}

func TestExampleConfigParses(t *testing.T) {
	env, home := testEnv(t)
	c := exampleConfig(t, env, testHash(t), nil)
	if c.Mode != "ssh" || c.SSH.Key != home+"/.ssh/tower" || !c.Access.Enabled || !c.Password.Enabled {
		t.Fatalf("example: %+v", c)
	}
}

func TestWebOptionsCarryTheSafetyDefaults(t *testing.T) {
	env, home := testEnv(t)
	hash := testHash(t)
	f := towertest.NewFake()
	for name, c := range map[string]*config.Config{"default": defaultConfig(t, env, hash), "example": exampleConfig(t, env, hash, nil)} {
		opt := webOptions(c, f, "v1.2.3")
		if !slices.Equal(opt.Protected, []string{"gateway"}) || !opt.AutoLock || !opt.ShareRepair || opt.ISODir != "/mnt/hdd/isos" ||
			opt.SharePaths != tower.DefaultSharePaths {
			t.Errorf("%s: protected %q auto-lock %v repair %v isos %q share paths %+v", name, opt.Protected, opt.AutoLock, opt.ShareRepair, opt.ISODir, opt.SharePaths)
		}
		if opt.Runner != f || !bytes.Equal(opt.Secret, c.Secret) || len(opt.Secret) != 32 || opt.StateDir != home+"/.local/state/towerui" ||
			opt.Version != "v1.2.3" || opt.TowerAddr != "tower" {
			t.Errorf("%s: runner %v secret %d bytes state %q version %q addr %q", name, opt.Runner == f, len(opt.Secret), opt.StateDir, opt.Version, opt.TowerAddr)
		}
		if string(opt.PasswordHash) != hash {
			t.Errorf("%s: password hash %q", name, opt.PasswordHash)
		}
	}

	def := webOptions(defaultConfig(t, env, hash), f, "v")
	if def.Access != nil || def.HealthReport != "" {
		t.Errorf("default: access %+v health %q", def.Access, def.HealthReport)
	}
	ex := webOptions(exampleConfig(t, env, hash, nil), f, "v")
	if ex.Access == nil || ex.Access.Team != "TEAM" || ex.Access.AUD != "AUD_TAG" || len(ex.Access.Emails) != 1 {
		t.Errorf("example: access %+v", ex.Access)
	}
	if ex.HealthReport != home+"/.local/state/srv-watchdog/tower-health.report" {
		t.Errorf("example: health %q", ex.HealthReport)
	}
	local := webOptions(exampleConfig(t, env, hash, func(s string) string {
		return strings.Replace(s, `mode = "ssh"`, `mode = "local"`, 1)
	}), f, "v")
	if name, _ := os.Hostname(); local.HealthReport != home+"/.local/state/srv-watchdog/tower-health.report" || local.TowerAddr != name {
		t.Errorf("local: health %q addr %q", local.HealthReport, local.TowerAddr)
	}
	accessOnly := webOptions(parseConfig(t, "[access]\nenabled = true\nteam = \"t\"\naud = \"a\"\nemails = [\"me@example.com\"]\n", env), f, "v")
	if accessOnly.PasswordHash != nil || accessOnly.Access == nil {
		t.Errorf("access only: hash %q access %+v", accessOnly.PasswordHash, accessOnly.Access)
	}
}

// signIn logs in with the password and returns the session cookie.
func signIn(t *testing.T, h http.Handler, password string) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"password": {password}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	return w.Result().Cookies()[0]
}

// post sends form to path as the signed-in browser does from one of Tower's own pages: same-origin.
func post(h http.Handler, cookie *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// The [vms] protected default reaches the running server: started from the example config, it
// refuses to delete gateway with the name typed back, and nothing runs under Tower's lock.
func TestExampleConfigRefusesDeletingGateway(t *testing.T) {
	env, home := testEnv(t)
	c := exampleConfig(t, env, testHash(t), nil)
	f := towertest.NewFake()
	// Shut off, so that only the protected rule stands in the way.
	f.Set(runner.Result{Stdout: []byte("Name:           gateway\nState:          shut off\nAutostart:      enable\n")}, tower.ArgvDominfo("gateway")...)
	s, err := web.New(webOptions(c, f, "v9.9.9-test"))
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	w := post(h, signIn(t, h, "hunter2"), "/vm/gateway/delete", url.Values{"confirm": {"gateway"}})
	u, _ := url.Parse(w.Header().Get("Location"))
	if w.Code != http.StatusSeeOther || !strings.Contains(u.Query().Get("err"), "gateway is protected") {
		t.Fatalf("delete gateway: %d %q", w.Code, w.Header().Get("Location"))
	}
	for _, argv := range f.Calls() {
		if strings.Contains(strings.Join(argv, " "), tower.LockPath) {
			t.Fatalf("ran under Tower's lock: %q", argv)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "state", "towerui", "deleted")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a definition was saved for a delete: %v", err)
	}
}

// checkFake is towertest's Tower with a finished job.
func checkFake() *runnertest.Fake {
	f := towertest.NewFake()
	f.Set(runner.Result{Stdout: []byte("tower-update toweros-20261015.1\n--towerui--\nok\n--towerui--\n0\n")}, tower.ArgvJobStatus...)
	return f
}

func TestCheckPrintsTowersState(t *testing.T) {
	env, _ := testEnv(t)
	var out bytes.Buffer
	if err := check(t.Context(), defaultConfig(t, env, testHash(t)), checkFake(), &out); err != nil {
		t.Fatalf("check: %v\n%s", err, out.String())
	}
	// The whole report on towertest's Tower, byte for byte.
	want := `host  toweros-20261007.2  free-for-VMs 21.5 GiB  uptime 48h17m45s
pool  hdd    ONLINE   6.9 TiB/21.8 TiB  scan: scrub repaired 0B in 07:32:17 with 0 errors on Tue Oct  6 09:36:01 2026
pool  nvme   ONLINE   1.8 TiB/5.5 TiB  scan: scrub in progress since Sat Oct 10 10:00:00 2026; 1311419616848 / 1969083654144 scanned at 1073741824/s, 655709808424 / 1969083654144 issued at 536870912/s; 0 repaired, 33.30% done, 00:40:46 to go
vm    gateway      running   20.0 GiB  30 vCPU  hostdevs []
vm    puck.v2      running   30.0 GiB  14 vCPU  hostdevs [0000:01:00.0 0000:01:00.1 0000:00:14.0]
vm    Desktop 11   shut off  16.0 GiB  8 vCPU  hostdevs [0000:01:00.0 0000:01:00.1 0000:00:14.0]
vm    puck         shut off  4.0 GiB  4 vCPU  hostdevs []
zfs   14 datasets, 9 snapshots
vms   protected=[gateway] isos=/mnt/hdd/isos
shares smb=served nfs=not installed on Tower (nfs-utils): no NFS server files /var/lib/samba/shares.conf /var/lib/nfs/shares.exports
share studio           /mnt/hdd/studio                  smb     towerOS's
share Frames           /mnt/hdd/studio/Gallery Frames   smb
share tank             /mnt/hdd/tank                    smb,nfs
job   none=false done=true rc=0 tower-update toweros-20261015.1
`
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// On a fresh towerOS (nvme and its nvme/sys alone: no hdd, no VM, no share, no job) the check
// passes and says so: a missing pool, VM tree or staging directory is not a failed read.
func TestCheckOnAFreshTower(t *testing.T) {
	env, _ := testEnv(t)
	f := towertest.NewFreshFake()
	f.Set(runner.Result{Stdout: []byte("--towerui--\n--towerui--\n")}, tower.ArgvJobStatus...)
	var out bytes.Buffer
	if err := check(t.Context(), defaultConfig(t, env, testHash(t)), f, &out); err != nil {
		t.Fatalf("check: %v\n%s", err, out.String())
	}
	want := `host  toweros-20261007.2  free-for-VMs 21.5 GiB  uptime 48h17m45s
pool  nvme   ONLINE   1.9 GiB/931.5 GiB  scan: none
zfs   6 datasets, 0 snapshots
vms   protected=[gateway] isos=/mnt/hdd/isos
shares smb=served nfs=not running on Tower (nfsd is not up) files /var/lib/samba/shares.conf /var/lib/nfs/shares.exports
job   none=true done=false rc=0 
`
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestCheckFailsOnAFailedSection(t *testing.T) {
	env, _ := testEnv(t)
	f := checkFake()
	f.Set(runner.Result{Stderr: []byte("no pools available\n"), Exit: 1}, tower.ArgvZpoolList...)
	var out bytes.Buffer
	err := check(t.Context(), defaultConfig(t, env, testHash(t)), f, &out)
	if err == nil || err.Error() != "1 section(s) failed" {
		t.Fatalf("err %v", err)
	}
	if !strings.HasSuffix(out.String(), "ERROR pools: zpool list -Hp: exit 1: no pools available\n") || !strings.Contains(out.String(), "\nvm    gateway ") {
		t.Fatalf("output:\n%s", out.String())
	}
}

func TestCheckFailsWhenTowerIsUnreachable(t *testing.T) {
	env, _ := testEnv(t)
	f := checkFake()
	f.SetErr(fmt.Errorf("%w: dial tcp 192.0.2.2:22: connection refused", runner.ErrTransport), tower.ArgvVirshList...)
	var out bytes.Buffer
	if err := check(t.Context(), defaultConfig(t, env, testHash(t)), f, &out); !errors.Is(err, runner.ErrTransport) || out.Len() != 0 {
		t.Fatalf("err %v, output %q", err, out.String())
	}
}

// The example's health report: read and judged where it exists, its error printed where not.
func TestCheckReadsTheHealthReport(t *testing.T) {
	env, home := testEnv(t)
	c := exampleConfig(t, env, testHash(t), nil)
	var out bytes.Buffer
	if err := check(t.Context(), c, checkFake(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\nhealth open "+home+"/.local/state/srv-watchdog/tower-health.report: no such file or directory\n") {
		t.Fatalf("output:\n%s", out.String())
	}
	if err := os.MkdirAll(filepath.Dir(c.Health.Report), 0o755); err != nil {
		t.Fatal(err)
	}
	report := fmt.Sprintf("tower-health 1\nnow %d\nzpool_x healthy\nearly ok\nlast_shutdown clean\npstore_records 0\noom_kill 0\nmce_lines 1\nend\n", time.Now().Unix())
	if err := os.WriteFile(c.Health.Report, []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := check(t.Context(), c, checkFake(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\nhealth ok=false mce_lines 1") {
		t.Fatalf("output:\n%s", out.String())
	}
}
