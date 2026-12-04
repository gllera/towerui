package config

import (
	"strings"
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
	if c.Shares.SMBConf != "/var/lib/samba/towerui-shares.conf" || c.Shares.NFSExports != "/var/lib/nfs/towerui.exports" || !c.Shares.Repair {
		t.Fatalf("shares defaults: %+v", c.Shares)
	}
}

func TestParseErrors(t *testing.T) {
	ok := map[string]string{"HOME": "/h", "TOWERUI_COOKIE_SECRET": secret}
	cases := map[string]struct {
		toml string
		env  map[string]string
	}{
		"no login":      {``, ok},
		"bad mode":      {"mode = \"telnet\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
		"access no aud": {"[access]\nenabled = true\nteam = \"t\"\nemails = [\"a@b\"]", ok},
		"bad hash":      {"[password]\nenabled = true\nhash = \"plain\"", ok},
		"typo key":      {"listne = \"x\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
		"no secret":     {"[password]\nenabled = true\nhash = \"$2a$x\"", map[string]string{"HOME": "/h"}},
		"short secret":  {"[password]\nenabled = true\nhash = \"$2a$x\"", map[string]string{"HOME": "/h", "TOWERUI_COOKIE_SECRET": "abcd"}},
		"empty email":   {"[access]\nenabled = true\nteam = \"t\"\naud = \"a\"\nemails = [\"me@x\", \"\"]", ok},
		"blank email":   {"[access]\nenabled = true\nteam = \"t\"\naud = \"a\"\nemails = [\"   \"]", ok},
		"relative smb":  {"[shares]\nsmb_conf = \"shares.conf\"\n[password]\nenabled = true\nhash = \"$2a$x\"", ok},
	}
	for name, c := range cases {
		if _, err := Parse([]byte(c.toml), env(c.env)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// towerOS links /etc/exports.d/towerui.exports to /var/lib/nfs/towerui.exports: a share file
// configured inside /etc/exports.d would be installed over that link (the old default did so).
func TestSharesNotInExportsD(t *testing.T) {
	base := "[password]\nenabled = true\nhash = \"$2a$12$x\"\n[shares]\n"
	e := env(map[string]string{"TOWERUI_COOKIE_SECRET": secret})
	for _, bad := range []string{
		`nfs_exports = "/etc/exports.d/towerui.exports"`,
		`nfs_exports = "/etc/exports.d/other.exports"`,
		`nfs_exports = "/etc//exports.d/./towerui.exports"`,
		`nfs_exports = "/etc/nfs/../exports.d/towerui.exports"`,
		`nfs_exports = "/etc/exports.d"`,
		`smb_conf = "/etc/exports.d/towerui-shares.conf"`,
	} {
		_, err := Parse([]byte(base+bad+"\n"), e)
		if err == nil || !strings.Contains(err.Error(), "/etc/exports.d") || !strings.Contains(err.Error(), "/var/lib/nfs/towerui.exports") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	for _, ok := range []string{`nfs_exports = "/var/lib/nfs/towerui.exports"`, `nfs_exports = "/etc/exports.dx/towerui.exports"`, `smb_conf = "/var/lib/samba/x.conf"`} {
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
