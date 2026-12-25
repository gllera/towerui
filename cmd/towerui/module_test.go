package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/config"
)

const moduleDir = "../../deploy/toweros/towerui"

// renderModule makes the towerOS module's /etc/towerui/config.toml and root's crontab as a towerOS
// build does: the engine replaces the placeholders (host.addr is "" on a DHCP host), then the
// module's render.sh runs with LAYER and the OPT_* variables (a list's values one per line).
func renderModule(t *testing.T, addr, port, isos, protected string) (cfg, crontab string) {
	t.Helper()
	tpl, err := os.ReadFile(filepath.Join(moduleDir, "files", "etc", "towerui", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer("{{host.addr}}", addr, "{{port}}", port).Replace(string(tpl))
	if strings.Contains(text, "{{") {
		t.Fatalf("a placeholder the engine does not know is left: %s", text)
	}
	layer := t.TempDir()
	conf := filepath.Join(layer, "etc", "towerui", "config.toml")
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(layer, "etc", "crontabs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", filepath.Join(moduleDir, "render.sh"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LAYER=" + layer, "OPT_isos=" + isos, "OPT_protected=" + protected, "OPT_port=" + port}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("render.sh: %v: %s", err, out)
	}
	b, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	c, err := os.ReadFile(filepath.Join(layer, "etc", "crontabs", "root"))
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(layer, "etc", "crontabs", "root")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("a crontab render.sh makes is 0600: %v %v", err, fi.Mode())
	}
	return string(b), string(c)
}

// The towerOS module's config is one towerui serves with: local mode, HTTPS with a certificate it
// makes on the dataset, on the host's address or, on a DHCP host, on every address; the password's
// hash, the cookie secret and the state on the dataset; the health report root's crontab writes;
// T1's share files; [vms] from the module's options, quoted for TOML. No HOME: OpenRC gives none.
func TestTowerOSModuleConfig(t *testing.T) {
	noHome := func(string) string { return "" }
	for _, h := range []struct{ addr, listen string }{{"192.0.2.10", "192.0.2.10:8443"}, {"", ":8443"}} {
		text, cron := renderModule(t, h.addr, "8443", `/mnt/hdd/my "isos"`, "gateway\nwin \"11\" \\ vm\n")
		c, err := config.Parse([]byte(text), noHome)
		if err != nil {
			t.Fatalf("%q: %v\n%s", h.addr, err, text)
		}
		if c.Mode != "local" || c.Listen != h.listen || c.State.Dir != "/var/lib/towerui" ||
			!c.TLS.SelfSigned || c.TLS.Cert != "/var/lib/towerui/tls.crt" || c.TLS.Key != "/var/lib/towerui/tls.key" ||
			!c.Password.Enabled || c.Password.Hash != "" || c.Password.HashFile != "/var/lib/towerui/password.hash" || c.Access.Enabled ||
			c.Health.Report != "/run/towerui/tower-health.report" || c.Secret != nil ||
			c.Shares.SMBConf != "/var/lib/samba/shares.conf" || c.Shares.NFSExports != "/var/lib/nfs/shares.exports" ||
			c.VMs.ISOs != `/mnt/hdd/my "isos"` || !slices.Equal(c.VMs.Protected, []string{"gateway", `win "11" \ vm`}) {
			t.Errorf("%q: %+v", h.addr, c)
		}
		// SMART every 30 minutes into a cache; the report every minute without SMART (no disk under TH_BYID), the cache added
		for _, line := range []string{
			"*/30\t*\t*\t*\t*\tmkdir -p /run/towerui && flock -n /run/towerui/smart.lock sh -c '/usr/local/bin/tower-health once | grep \"^smart \" > /run/towerui/.smart; mv /run/towerui/.smart /run/towerui/smart'\n",
			"*\t*\t*\t*\t*\tmkdir -p /run/towerui && flock -n /run/towerui/health.lock sh -c 'TH_BYID=/nonexistent /usr/local/bin/tower-health once | grep -vx end > /run/towerui/.tower-health.report && { cat /run/towerui/smart 2> /dev/null; echo end; } >> /run/towerui/.tower-health.report && mv /run/towerui/.tower-health.report /run/towerui/tower-health.report'\n",
		} {
			if !strings.Contains(cron, line) {
				t.Errorf("crontab lacks %q:\n%s", line, cron)
			}
		}
	}
	text, _ := renderModule(t, "192.0.2.10", "8443", "/mnt/hdd/isos", "")
	c, err := config.Parse([]byte(text), noHome)
	if err != nil || !slices.Equal(c.VMs.Protected, []string{"gateway"}) || strings.Contains(text, "protected =") {
		t.Fatalf("no protected VM given: towerui's default: %v %q\n%s", err, c.VMs.Protected, text)
	}
}

// The README's system.conf snippets are values as towerOS reads them: its grammar has no comment
// after a value, so one there becomes part of the value, a VM's name or an email that then matches
// nothing. A comment is on a line of its own.
func TestReadmeSystemConfHasNoTrailingComment(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	in, options := false, 0
	for i, line := range strings.Split(string(b), "\n") {
		line, indented := strings.CutPrefix(line, "    ")
		switch key, value, ok := strings.Cut(line, " = "); {
		case line == "[module towerui]":
			in = true
		case !indented:
			in = false
		case in && ok && !strings.HasPrefix(key, "#"):
			options++
			if strings.Contains(value, "#") {
				t.Errorf("README.md:%d: %s takes its comment into the value %q", i+1, key, value)
			}
		}
	}
	if options < 9 {
		t.Fatalf("%d options seen in the README's [module towerui] blocks, want the two blocks' 9", options)
	}
}
