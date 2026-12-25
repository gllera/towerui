// Package config reads towerui's TOML config, and the cookie secret from the environment or the
// state directory.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/gllera/towerui/internal/tower"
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
	Enabled  bool   `toml:"enabled"`
	Hash     string `toml:"hash"`
	HashFile string `toml:"hash_file"` // the other way to give the hash: a file towerui set-password writes, read at each login
}

// State is where towerui keeps what outlives it: deleted VMs' definitions, the cookie secret when
// the environment gives none, and a self-signed certificate.
type State struct {
	Dir string `toml:"dir"`
}

// TLS serves HTTPS from a PEM certificate and key. SelfSigned names them in the state directory
// unless they are named, and has towerui make them when neither exists.
type TLS struct {
	Cert       string `toml:"cert"`
	Key        string `toml:"key"`
	SelfSigned bool   `toml:"self_signed"`
}

// Enabled reports whether towerui serves HTTPS.
func (t TLS) Enabled() bool { return t.Cert != "" }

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
	State    State    `toml:"state"`
	TLS      TLS      `toml:"tls"`
	Secret   []byte   `toml:"-"` // TOWERUI_COOKIE_SECRET, hex, ≥ 32 bytes; nil without it (ReadOrMakeSecret)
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
		State:  State{Dir: "~/.local/state/towerui"},
		VMs:    VMs{ISOs: "/mnt/hdd/isos"},
		Shares: Shares{SMBConf: tower.DefaultSMBFile, NFSExports: tower.DefaultNFSFile, Repair: true},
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
	// towerOS links /etc/exports.d/shares.exports to the persistent file; towerui installs its
	// files by rename, which would put a RAM file over that link.
	for _, p := range []string{c.Shares.SMBConf, c.Shares.NFSExports} {
		if cp := path.Clean(p); cp == "/etc/exports.d" || strings.HasPrefix(cp, "/etc/exports.d/") {
			return nil, fmt.Errorf("config: [shares] %s is in /etc/exports.d, where towerOS links shares.exports to %s: drop the key or set %[2]s", p, tower.DefaultNFSFile)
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
	c.State.Dir, c.Password.HashFile, c.TLS.Cert, c.TLS.Key = tilde(c.State.Dir), tilde(c.Password.HashFile), tilde(c.TLS.Cert), tilde(c.TLS.Key)
	if !strings.HasPrefix(c.State.Dir, "/") {
		return nil, errors.New("config: [state] dir must be an absolute path")
	}
	if c.TLS.SelfSigned {
		if c.TLS.Cert == "" && c.TLS.Key == "" {
			c.TLS.Cert, c.TLS.Key = c.State.Dir+"/tls.crt", c.State.Dir+"/tls.key"
		}
	}
	if (c.TLS.Cert == "") != (c.TLS.Key == "") {
		return nil, errors.New("config: [tls] needs both cert and key")
	}
	if c.TLS.Enabled() && (!strings.HasPrefix(c.TLS.Cert, "/") || !strings.HasPrefix(c.TLS.Key, "/")) {
		return nil, errors.New("config: [tls] cert and key must be absolute paths")
	}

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
	if c.Password.Enabled {
		switch {
		case c.Password.Hash != "" && c.Password.HashFile != "":
			return nil, errors.New("config: [password] takes hash or hash_file, not both")
		case c.Password.HashFile != "":
			if !strings.HasPrefix(c.Password.HashFile, "/") {
				return nil, errors.New("config: [password] hash_file must be an absolute path")
			}
		case !strings.HasPrefix(c.Password.Hash, "$2"):
			return nil, errors.New("config: [password] hash must be a bcrypt hash (towerui hash-password), or name a hash_file")
		}
	}
	if v := getenv("TOWERUI_COOKIE_SECRET"); v != "" {
		sec, err := decodeSecret(v)
		if err != nil {
			return nil, fmt.Errorf("config: TOWERUI_COOKIE_SECRET %w", err)
		}
		c.Secret = sec
	}
	return &c, nil
}

func decodeSecret(v string) ([]byte, error) {
	sec, err := hex.DecodeString(v)
	if err != nil || len(sec) < 32 {
		return nil, errors.New("must be ≥ 32 random bytes in hex (openssl rand -hex 32)")
	}
	return sec, nil
}

// ReadOrMakeSecret is the cookie secret kept in dir/cookie-secret, made (32 random bytes in hex,
// mode 0600, dir made 0700 when missing) the first time. A file that is not such a secret is an
// error rather than replaced: a new secret would sign everyone out without a word.
func ReadOrMakeSecret(dir string) ([]byte, error) {
	f := filepath.Join(dir, "cookie-secret")
	b, err := os.ReadFile(f)
	if err == nil {
		sec, err := decodeSecret(strings.TrimSpace(string(b)))
		if err != nil {
			return nil, fmt.Errorf("config: %s %w", f, err)
		}
		return sec, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("config: %w", err)
	}
	sec := make([]byte, 32)
	if _, err := rand.Read(sec); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	// Written whole beside it first: a file cut short by a full pool or a crash would be refused by
	// every later start.
	w, err := os.CreateTemp(dir, ".cookie-secret.*") // 0600
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	defer func() { _ = os.Remove(w.Name()) }()
	_, err = fmt.Fprintln(w, hex.EncodeToString(sec))
	if err == nil {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Link(w.Name(), f) // refuses a file that is there: two starts racing keep the first one's secret
	}
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return sec, nil
}
