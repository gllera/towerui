package config

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

var secret = strings.Repeat("ab", 32)

func TestParseDefaultsAndTilde(t *testing.T) {
	c, err := Parse([]byte(`
[password]
enabled = true
hash = "$2a$12$abcdefghijklmnopqrstuuabcdefghijklmnopqrstuvwxyzABCDE"
[health]
report = "~/.local/state/srv-watchdog/tower-health.report"
`), env(map[string]string{"HOME": "/home/u", "TOWERUI_COOKIE_SECRET": secret}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8095" || c.Mode != "ssh" || c.SSH.Host != "tower:22" || c.SSH.User != "root" {
		t.Fatalf("defaults: %+v", c)
	}
	if c.SSH.Key != "/home/u/.ssh/tower" || c.SSH.KnownHosts != "/home/u/.ssh/known_hosts" || c.Health.Report != "/home/u/.local/state/srv-watchdog/tower-health.report" {
		t.Fatalf("tilde: %+v %+v", c.SSH, c.Health)
	}
	if len(c.Secret) != 32 {
		t.Fatalf("secret %d bytes", len(c.Secret))
	}
	if c.Shares.SMBConf != "/var/lib/samba/shares.conf" || c.Shares.NFSExports != "/var/lib/nfs/shares.exports" || !c.Shares.Repair {
		t.Fatalf("shares defaults: %+v", c.Shares)
	}
}

func TestParseErrors(t *testing.T) {
	ok := map[string]string{"HOME": "/h", "TOWERUI_COOKIE_SECRET": secret}
	cases := map[string]struct {
		toml string
		env  map[string]string
	}{
		"no login":       {``, ok},
		"bad mode":       {"mode = \"telnet\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
		"access no aud":  {"[access]\nenabled = true\nteam = \"t\"\nemails = [\"a@b\"]", ok},
		"bad hash":       {"[password]\nenabled = true\nhash = \"plain\"", ok},
		"typo key":       {"listne = \"x\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
		"short secret":   {"[password]\nenabled = true\nhash = \"$2a$x\"", map[string]string{"HOME": "/h", "TOWERUI_COOKIE_SECRET": "abcd"}},
		"hash and file":  {"[password]\nenabled = true\nhash = \"$2a$x\"\nhash_file = \"/var/lib/towerui/password.hash\"", ok},
		"no hash":        {"[password]\nenabled = true", ok},
		"relative file":  {"[password]\nenabled = true\nhash_file = \"password.hash\"", ok},
		"relative state": {"[state]\ndir = \"state\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
		"cert, no key":   {"[tls]\ncert = \"/c.pem\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
		"key, no cert":   {"[tls]\nkey = \"/k.pem\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
		"relative cert":  {"[tls]\ncert = \"c.pem\"\nkey = \"/k.pem\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
		"empty email":    {"[access]\nenabled = true\nteam = \"t\"\naud = \"a\"\nemails = [\"me@x\", \"\"]", ok},
		"blank email":    {"[access]\nenabled = true\nteam = \"t\"\naud = \"a\"\nemails = [\"   \"]", ok},
		"relative smb":   {"[shares]\nsmb_conf = \"shares.conf\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
	}
	for name, c := range cases {
		if _, err := Parse([]byte(c.toml), env(c.env)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// The state directory defaults to ~/.local/state/towerui and takes ~/; on a towerOS host it is
// the dataset's mount point.
func TestStateDir(t *testing.T) {
	e := env(map[string]string{"HOME": "/home/u", "TOWERUI_COOKIE_SECRET": secret})
	c, err := Parse([]byte("[password]\nenabled = true\nhash = \"$2a$x\""), e)
	if err != nil || c.State.Dir != "/home/u/.local/state/towerui" {
		t.Fatalf("default: %v %q", err, c.State.Dir)
	}
	c, err = Parse([]byte("[state]\ndir = \"/var/lib/towerui\"\n[password]\nenabled = true\nhash = \"$2a$x\""), e)
	if err != nil || c.State.Dir != "/var/lib/towerui" {
		t.Fatalf("explicit: %v %q", err, c.State.Dir)
	}
}

// Without TOWERUI_COOKIE_SECRET the config parses with no secret: serve then takes the state
// directory's (ReadOrMakeSecret).
func TestSecretMayComeLater(t *testing.T) {
	c, err := Parse([]byte("[password]\nenabled = true\nhash = \"$2a$x\""), env(map[string]string{"HOME": "/h"}))
	if err != nil || c.Secret != nil {
		t.Fatalf("%v %x", err, c.Secret)
	}
}

// The password hash may come from a file, so that it is set on the host and stays out of the
// config: a path that takes ~/, the other way to give the hash.
func TestPasswordHashFile(t *testing.T) {
	c, err := Parse([]byte("[password]\nenabled = true\nhash_file = \"~/pw.hash\""), env(map[string]string{"HOME": "/home/u", "TOWERUI_COOKIE_SECRET": secret}))
	if err != nil || c.Password.HashFile != "/home/u/pw.hash" || c.Password.Hash != "" {
		t.Fatalf("%v %+v", err, c.Password)
	}
}

// [tls] serves HTTPS from a PEM certificate and key; self_signed puts them in the state directory
// unless they are named, and towerui makes them when neither exists. Without it, plain HTTP.
func TestTLS(t *testing.T) {
	e := env(map[string]string{"HOME": "/home/u", "TOWERUI_COOKIE_SECRET": secret})
	const pw = "[password]\nenabled = true\nhash = \"$2a$x\"\n"
	c, err := Parse([]byte(pw), e)
	if err != nil || c.TLS.Enabled() {
		t.Fatalf("none: %v %+v", err, c.TLS)
	}
	c, err = Parse([]byte(pw+"[state]\ndir = \"/var/lib/towerui\"\n[tls]\nself_signed = true"), e)
	if err != nil || !c.TLS.Enabled() || c.TLS.Cert != "/var/lib/towerui/tls.crt" || c.TLS.Key != "/var/lib/towerui/tls.key" {
		t.Fatalf("self-signed: %v %+v", err, c.TLS)
	}
	c, err = Parse([]byte(pw+"[tls]\ncert = \"~/c.pem\"\nkey = \"/etc/k.pem\""), e)
	if err != nil || !c.TLS.Enabled() || c.TLS.SelfSigned || c.TLS.Cert != "/home/u/c.pem" || c.TLS.Key != "/etc/k.pem" {
		t.Fatalf("named: %v %+v", err, c.TLS)
	}
}

// ReadOrMakeSecret keeps the cookie secret in the state directory: made once (32 random bytes in
// hex, mode 0600, the directory made 0700 when missing), then read back; a file that is not such a
// secret is refused rather than replaced, since replacing it would sign everyone out.
func TestReadOrMakeSecret(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	a, err := ReadOrMakeSecret(dir)
	if err != nil || len(a) != 32 {
		t.Fatalf("made: %v %x", err, a)
	}
	fi, err := os.Stat(filepath.Join(dir, "cookie-secret"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", err, fi)
	}
	if di, err := os.Stat(dir); err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("dir: %v %v", err, di)
	}
	b, err := ReadOrMakeSecret(dir)
	if err != nil || string(a) != string(b) {
		t.Fatalf("read back: %v %x %x", err, a, b)
	}
	if err := os.WriteFile(filepath.Join(dir, "cookie-secret"), []byte("abcd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOrMakeSecret(dir); err == nil {
		t.Fatal("a short secret must be refused")
	}
}

// A start whose write of the secret fails half way, on a full pool say, leaves no file: a cut one
// would be refused by every start after it, with room again.
func TestSecretCutShortIsMadeAgain(t *testing.T) {
	dir := t.TempDir()
	var was syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &was); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 10, Max: was.Max}); err != nil {
		t.Fatal(err)
	}
	_, err := ReadOrMakeSecret(dir)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &was); err != nil {
		t.Fatal(err)
	}
	if err == nil {
		t.Fatal("a secret cut at 10 bytes was taken")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("the failed write left %v", left)
	}
	if sec, err := ReadOrMakeSecret(dir); err != nil || len(sec) != 32 {
		t.Fatalf("with room again: %v", err)
	}
}

// towerOS links /etc/exports.d/shares.exports to /var/lib/nfs/shares.exports: a share file
// configured inside /etc/exports.d would be installed over that link (the old default did so).
func TestSharesNotInExportsD(t *testing.T) {
	base := "[password]\nenabled = true\nhash = \"$2a$12$x\"\n[shares]\n"
	e := env(map[string]string{"TOWERUI_COOKIE_SECRET": secret})
	for _, bad := range []string{
		`nfs_exports = "/etc/exports.d/shares.exports"`,
		`nfs_exports = "/etc/exports.d/other.exports"`,
		`nfs_exports = "/etc//exports.d/./shares.exports"`,
		`nfs_exports = "/etc/nfs/../exports.d/shares.exports"`,
		`nfs_exports = "/etc/exports.d"`,
		`smb_conf = "/etc/exports.d/shares.conf"`,
	} {
		_, err := Parse([]byte(base+bad+"\n"), e)
		if err == nil || !strings.Contains(err.Error(), "/etc/exports.d") || !strings.Contains(err.Error(), "/var/lib/nfs/shares.exports") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// the names of a towerOS from before its public base (R173) stay configurable
	for _, ok := range []string{`nfs_exports = "/var/lib/nfs/shares.exports"`, `nfs_exports = "/etc/exports.dx/shares.exports"`, `smb_conf = "/var/lib/samba/x.conf"`,
		`smb_conf = "/var/lib/samba/towerui-shares.conf"`, `nfs_exports = "/var/lib/nfs/towerui.exports"`} {
		if _, err := Parse([]byte(base+ok+"\n"), e); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

func TestParseAccess(t *testing.T) {
	c, err := Parse([]byte("mode = \"local\"\n[access]\nenabled = true\nteam = \"example\"\naud = \"abc\"\nemails = [\"me@x\"]"),
		env(map[string]string{"HOME": "/h", "TOWERUI_COOKIE_SECRET": secret}))
	if err != nil || c.Mode != "local" || !c.Access.Enabled || c.Password.Enabled {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestAutoLockDefaultsOn(t *testing.T) {
	base := "[password]\nenabled = true\nhash = \"$2a$12$x\"\n"
	c, err := Parse([]byte(base), env(map[string]string{"TOWERUI_COOKIE_SECRET": secret}))
	if err != nil || !c.ZFS.AutoLock {
		t.Fatalf("default: %+v %v", c, err)
	}
	c, err = Parse([]byte(base+"[zfs]\nauto_lock = false\n"), env(map[string]string{"TOWERUI_COOKIE_SECRET": secret}))
	if err != nil || c.ZFS.AutoLock {
		t.Fatalf("off: %+v %v", c, err)
	}
}

func TestVMsDefaults(t *testing.T) {
	c, err := Parse([]byte("[password]\nenabled = true\nhash = \"$2a$12$x\"\n"), env(map[string]string{"TOWERUI_COOKIE_SECRET": secret}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.VMs.Protected) != 1 || c.VMs.Protected[0] != "gateway" || c.VMs.ISOs != "/mnt/hdd/isos" {
		t.Fatalf("defaults: %+v", c.VMs)
	}
}

func TestVMsExplicit(t *testing.T) {
	base := "[password]\nenabled = true\nhash = \"$2a$12$x\"\n"
	e := env(map[string]string{"TOWERUI_COOKIE_SECRET": secret})
	c, err := Parse([]byte(base+"[vms]\nprotected = []\n"), e)
	if err != nil || len(c.VMs.Protected) != 0 {
		t.Fatalf("empty list: %+v %v", c.VMs, err)
	}
	c, err = Parse([]byte(base+"[vms]\nisos = \"/mnt/hdd/iso\"\n"), e)
	if err != nil || c.VMs.ISOs != "/mnt/hdd/iso" || len(c.VMs.Protected) != 1 {
		t.Fatalf("isos: %+v %v", c.VMs, err)
	}
	if _, err = Parse([]byte(base+"[vms]\nisos = \"relative\"\n"), e); err == nil || !strings.Contains(err.Error(), "isos must be an absolute path") {
		t.Fatalf("relative isos: %v", err)
	}
}

func TestTowerOSTunnelConfigLoads(t *testing.T) {
	c, err := Load("../../deploy/toweros/testdata/tunnel.config.toml", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != "local" || c.Listen != "127.0.0.1:8095" || !c.Access.Enabled || c.Password.Enabled || c.TLS.Enabled() {
		t.Fatalf("tunnel config: %+v", c)
	}
	if c.Access.Team != "example" || len(c.Access.Emails) != 2 {
		t.Fatalf("access: %+v", c.Access)
	}
}
