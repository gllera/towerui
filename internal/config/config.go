// Package config reads towerui's TOML config and the cookie secret from the environment.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/BurntSushi/toml"
)

type SSH struct {
	Host       string `toml:"host"`
	User       string `toml:"user"`
	Key        string `toml:"key"`
	KnownHosts string `toml:"known_hosts"`
}

type Access struct {
	Enabled bool     `toml:"enabled"`
	Team    string   `toml:"team"`
	AUD     string   `toml:"aud"`
	Emails  []string `toml:"emails"`
}

type Password struct {
	Enabled bool   `toml:"enabled"`
	Hash    string `toml:"hash"`
}

type Health struct {
	Report string `toml:"report"`
}

type ZFS struct {
	AutoLock bool `toml:"auto_lock"` // unload a VM disk's key again once the VM has stopped
}

// Shares holds where towerui's rendered share files live on Tower and whether the sweep repairs them.
type Shares struct {
	SMBConf    string `toml:"smb_conf"`    // the Samba include file, on the persistent nvme/sys/samba
	NFSExports string `toml:"nfs_exports"` // the NFS exports file, on the persistent nvme/sys/nfs (towerOS links it from /etc/exports.d)
	Repair     bool   `toml:"repair"`      // the sweep rewrites a file that drifted from the properties
}

// VMs holds Part 2's VM-lifecycle settings.
type VMs struct {
	Protected []string `toml:"protected"` // never deleted or redefined from the UI; default ["gateway"]
	ISOs      string   `toml:"isos"`      // the ISO directory on Tower shown on the New VM form
}

type Config struct {
	VMs      VMs      `toml:"vms"`
	Shares   Shares   `toml:"shares"`
	ZFS      ZFS      `toml:"zfs"`
	Listen   string   `toml:"listen"`
	Mode     string   `toml:"mode"` // "ssh" or "local"
	SSH      SSH      `toml:"ssh"`
	Access   Access   `toml:"access"`
	Password Password `toml:"password"`
	Health   Health   `toml:"health"`
	Secret   []byte   `toml:"-"` // TOWERUI_COOKIE_SECRET, hex, ≥ 32 bytes
}

func Load(path string, getenv func(string) string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data, getenv)
}

func Parse(data []byte, getenv func(string) string) (*Config, error) {
	c := Config{
		Listen: "127.0.0.1:8095",
		Mode:   "ssh",
		SSH:    SSH{Host: "tower:22", User: "root", Key: "~/.ssh/tower", KnownHosts: "~/.ssh/known_hosts"},
		ZFS:    ZFS{AutoLock: true},
		VMs:    VMs{ISOs: "/mnt/hdd/isos"},
		Shares: Shares{SMBConf: "/var/lib/samba/towerui-shares.conf", NFSExports: "/var/lib/nfs/towerui.exports", Repair: true},
	}
	md, err := toml.Decode(string(data), &c)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		return nil, fmt.Errorf("config: unknown keys %v", u)
	}
	// An absent list keeps gateway protected; an explicit empty list unprotects everything.
	if !md.IsDefined("vms", "protected") {
		c.VMs.Protected = []string{"gateway"}
	}
	if !strings.HasPrefix(c.VMs.ISOs, "/") {
		return nil, errors.New("config: [vms] isos must be an absolute path")
	}
	if !strings.HasPrefix(c.Shares.SMBConf, "/") || !strings.HasPrefix(c.Shares.NFSExports, "/") {
		return nil, errors.New("config: [shares] smb_conf and nfs_exports must be absolute paths")
	}
	// towerOS links /etc/exports.d/towerui.exports to the persistent file; towerui installs its
	// files by rename, which would put a RAM file over that link.
	for _, p := range []string{c.Shares.SMBConf, c.Shares.NFSExports} {
		if cp := path.Clean(p); cp == "/etc/exports.d" || strings.HasPrefix(cp, "/etc/exports.d/") {
			return nil, fmt.Errorf("config: [shares] %s is in /etc/exports.d, where towerOS links towerui.exports to /var/lib/nfs/towerui.exports: drop the key or set /var/lib/nfs/towerui.exports", p)
		}
	}
	home := getenv("HOME")
	tilde := func(p string) string {
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			return home + "/" + rest
		}
		return p
	}
	c.SSH.Key, c.SSH.KnownHosts, c.Health.Report = tilde(c.SSH.Key), tilde(c.SSH.KnownHosts), tilde(c.Health.Report)

	if c.Mode != "ssh" && c.Mode != "local" {
		return nil, fmt.Errorf("config: mode %q (want ssh or local)", c.Mode)
	}
	if !c.Access.Enabled && !c.Password.Enabled {
		return nil, errors.New("config: enable [access] or [password]: refusing to serve without a login")
	}
	if c.Access.Enabled {
		if c.Access.Team == "" || c.Access.AUD == "" || len(c.Access.Emails) == 0 {
			return nil, errors.New("config: [access] needs team, aud and emails")
		}
		// The JWT verifier matches emails against this list; an empty entry
		// would match a token that carries no email claim.
		for _, e := range c.Access.Emails {
			if strings.TrimSpace(e) == "" {
				return nil, errors.New("config: [access] emails must not contain empty entries")
			}
		}
	}
	if c.Password.Enabled && !strings.HasPrefix(c.Password.Hash, "$2") {
		return nil, errors.New("config: [password] hash must be a bcrypt hash (towerui hash-password)")
	}
	sec, err := hex.DecodeString(getenv("TOWERUI_COOKIE_SECRET"))
	if err != nil || len(sec) < 32 {
		return nil, errors.New("config: TOWERUI_COOKIE_SECRET must be ≥ 32 random bytes in hex (openssl rand -hex 32)")
	}
	c.Secret = sec
	return &c, nil
}
