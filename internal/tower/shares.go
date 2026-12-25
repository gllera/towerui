package tower

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// The shares themselves are folder shares, recorded on the pool (folders.go); this file holds what
// they are rendered into on Tower (the Samba include and the NFS exports file), the parsed SMB and
// NFS settings and the probe of what Tower can serve.
const (
	// The names are towerOS's (its public base, R173): the samba module's smb.conf includes the
	// Samba file, and the nfs module links /etc/exports.d/shares.exports to the exports file. A
	// towerOS from before it used towerui-shares.conf and towerui.exports: set [shares] there.
	DefaultSMBFile = "/var/lib/samba/shares.conf"
	// The exports file lives on nvme/sys/nfs, which towerOS's nfs script mounts at /var/lib/nfs
	// and links from /etc/exports.d, so it outlives a boot like the Samba one (towerOS R149).
	DefaultNFSFile = "/var/lib/nfs/shares.exports"

	// DefaultOwner is who writes through a share when no owner is chosen: nobody, in the group
	// users (65534:100 on towerOS), the convention studio and every candidate on Tower follow.
	DefaultOwner = "nobody"
	defaultUID   = 65534
	defaultGID   = 100
	defaultGroup = "users"
)

var (
	reShareName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)
	reShareUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	reHostname  = regexp.MustCompile(`^[*?A-Za-z0-9][*?A-Za-z0-9.-]*$`)
	reComment   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._,()-]{0,63}$`)
)

// SMBShare is the SMB part of a folder share.
type SMBShare struct {
	Access  string   // guest-rw: anyone reads and writes; guest-ro: anyone reads, Users write; users: only members
	Users   []string // passdb users who write
	Readers []string // passdb users who only read (smb=users)
	Comment string   // shown by clients beside the name; "" for none
	Hidden  bool     // browseable = no: reachable by name, not listed
}

// Writable is true when someone can write through the share: guest-rw, or a write list (users).
// guest-ro without users and smb=users with only readers are read-only.
func (s SMBShare) Writable() bool { return s.Access == "guest-rw" || len(s.Users) > 0 }

// Narrows is true when next (nil: no SMB part any more) takes something from someone who has it
// under s (nil: there was none): writing or reading through the share. The owner, the comment and
// the listing are not access.
func (s *SMBShare) Narrows(next *SMBShare) bool {
	if s == nil {
		return false
	}
	if next == nil {
		return true
	}
	lost := func(all, nextAll bool, who, nextWho []string) bool {
		if nextAll {
			return false
		}
		return all || slices.ContainsFunc(who, func(u string) bool { return !slices.Contains(nextWho, u) })
	}
	return lost(s.Access == "guest-rw", next.Access == "guest-rw", s.Users, next.Users) ||
		lost(s.Access != "users", next.Access != "users", slices.Concat(s.Users, s.Readers), slices.Concat(next.Users, next.Readers))
}

// NFSShare is the NFS part of a folder share.
type NFSShare struct {
	Clients []string // IPv4 addresses, IPv4 CIDRs, hostnames (with * and ? wildcards) or *
	RW      bool
}

// UniqueClients is l with each client once, the first time it is named: exportfs -ra fails on one
// given twice for a folder, a name in another case included.
func UniqueClients(l []string) []string {
	var out []string
	for _, c := range l {
		if !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, c) }) {
			out = append(out, c)
		}
	}
	return out
}

// tokens splits a property value into its key=value pairs, each key once.
func tokens(v string) (map[string]string, error) {
	m := map[string]string{}
	for _, f := range strings.Fields(v) {
		k, val, ok := strings.Cut(f, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%q is not key=value", f)
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("%s given twice", k)
		}
		m[k] = val
	}
	return m, nil
}

func unknownKeys(m map[string]string, known ...string) error {
	for k := range m {
		found := false
		for _, kk := range known {
			found = found || k == kk
		}
		if !found {
			return fmt.Errorf("unknown key %q", k)
		}
	}
	return nil
}

func userList(v string) ([]string, error) {
	if v == "" {
		return nil, nil
	}
	l := strings.Split(v, ";")
	for _, u := range l {
		if !reShareUser.MatchString(u) {
			return nil, fmt.Errorf("user %q: lowercase letters, digits, _ - only", u)
		}
	}
	return l, nil
}

// ValidOwner checks an owner account name's shape; the policy checks it exists on Tower.
func ValidOwner(o string) error {
	if o != "" && !reShareUser.MatchString(o) {
		return fmt.Errorf("owner %q: lowercase letters, digits, _ - only", o)
	}
	return nil
}

// parseSMB reads the SMB part of a share's value from its tokens (ParseShare's, smb= given):
// the access mode, users=, readers=, comment= and browseable=.
func parseSMB(m map[string]string) (*SMBShare, error) {
	s := &SMBShare{Access: m["smb"]}
	switch s.Access {
	case "guest-rw", "guest-ro", "users":
	default:
		return nil, fmt.Errorf("smb %q: guest-rw, guest-ro or users", s.Access)
	}
	var err error
	if s.Users, err = userList(m["users"]); err != nil {
		return nil, err
	}
	if s.Readers, err = userList(m["readers"]); err != nil {
		return nil, err
	}
	if s.Access == "users" && len(s.Users) == 0 && len(s.Readers) == 0 {
		return nil, errors.New("smb=users needs at least one user")
	}
	if s.Access != "users" && len(s.Readers) > 0 {
		return nil, errors.New("readers only go with smb=users (anyone reads the guest modes)")
	}
	if c := m["comment"]; c != "" {
		if s.Comment, err = url.QueryUnescape(c); err != nil || !reComment.MatchString(s.Comment) {
			return nil, fmt.Errorf("comment %q: letters, digits, spaces and . _ , ( ) - only, 64 at most", c)
		}
	}
	switch m["browseable"] {
	case "", "yes":
	case "no":
		s.Hidden = true
	default:
		return nil, fmt.Errorf("browseable %q: yes or no", m["browseable"])
	}
	return s, nil
}

// ValidClient checks one NFS client: an IPv4 address, an IPv4 CIDR, a hostname (with * and ?
// wildcards, as exports(5) takes them) or *.
func ValidClient(c string) error {
	if c == "*" {
		return nil
	}
	if a, err := netip.ParseAddr(c); err == nil {
		if a.Is4() {
			return nil
		}
		return fmt.Errorf("client %q: IPv4 only", c)
	}
	if strings.Contains(c, "/") {
		if p, err := netip.ParsePrefix(c); err == nil && p.Addr().Is4() {
			return nil
		}
		return fmt.Errorf("client %q: not an IPv4 network", c)
	}
	if !reHostname.MatchString(c) || strings.Trim(c, "0123456789.") == "" {
		return fmt.Errorf("client %q: an IPv4 address, an IPv4 network, a hostname (* and ? allowed) or *", c)
	}
	return nil
}

// Account is a Tower account a share's writes may land as: a login-range user or nobody.
type Account struct {
	Name     string
	UID, GID int
	Group    string // the primary group's name
}

// Shares is the shares section of the state: what Tower can serve and what it serves now.
type Shares struct {
	SMBIncluded bool      // the image's smb.conf includes towerui's file
	Sections    []string  // the image's smb.conf section names (global, studio, …)
	Users       []string  // passdb users (pdbedit -L)
	ImageUsers  []string  // users the image's smb.conf names in its own sections' lists
	Accounts    []Account // Tower accounts an owner may be (uid ≥ 1000, and nobody)
	NFSTools    bool      // exportfs is installed (nfs-utils)
	NFSServer   bool      // and nfsd is up: its threads run (/proc/fs/nfsd/threads above 0)
	SMBText     string    // the current text of the rendered files on Tower ("" when absent)
	NFSText     string
	Records     []ShareRecord     // the folder shares recorded on the datasets, sorted by key
	ImagePaths  map[string]string // the image's smb.conf section → its path =
	Paths       SharePaths        // the rendered files this state's probe read, and its writes go to
}

// HasSection is true when the image's smb.conf defines name (case-insensitively, as Samba does).
func (sh *Shares) HasSection(name string) bool {
	return slices.ContainsFunc(sh.Sections, func(s string) bool { return strings.EqualFold(s, name) })
}

func (sh *Shares) HasUser(u string) bool { return slices.Contains(sh.Users, u) }

// Account returns the named account, or nil. "" is the default owner, nobody in users.
func (sh *Shares) Account(name string) *Account {
	if name == "" {
		return &Account{Name: DefaultOwner, UID: defaultUID, GID: defaultGID, Group: defaultGroup}
	}
	return find(sh.Accounts, func(a *Account) bool { return a.Name == name })
}

// probeScript prints what the policy needs to know about Tower's Samba and NFS, then the text of
// both rendered files. $1 the SMB file, $2 the NFS file.
const probeScript = `R=${TOWERUI_R:-}
PATH=$PATH:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
conf=$R/etc/samba/smb.conf
# an uncommented "include = <file>" line, the value exact (a commented one is not an include)
if sed -n 's/^[[:space:]]*include[[:space:]]*=[[:space:]]*//p' "$conf" 2>/dev/null | sed 's/[[:space:]]*$//' | grep -qxF "$1"; then echo smb-include=1; else echo smb-include=0; fi
sed -n 's/^\[\(.*\)\]$/section=\1/p' "$conf" 2>/dev/null
# the users the image's own sections name (write list, valid users, read list): never removable here
sed -n 's/^[[:space:]]*\(write list\|valid users\|read list\)[[:space:]]*=[[:space:]]*//p' "$conf" 2>/dev/null | tr ' ,' '\n\n' | sed -n 's/^\([a-z_][a-z0-9_-]*\)$/imageuser=\1/p'
# each section's own path =, so a folder share can tell the image's data from its own
awk '/^\[/ { sec = $0; sub(/^\[/, "", sec); sub(/\][[:space:]]*$/, "", sec); next } sec != "" && /^[[:space:]]*path[[:space:]]*=/ { v = $0; sub(/^[^=]*=[[:space:]]*/, "", v); sub(/[[:space:]]+$/, "", v); print "imagepath=" sec ":" v }' "$conf" 2>/dev/null
pdbedit -L 2>/dev/null | cut -d: -f1 | sed 's/^/user=/'
# the accounts an owner may be: the login range and nobody, with the primary group's name; one whose
# primary gid has no name in /etc/group is left out (Samba's force group takes a name), and so is
# one whose name is no user's shape (it is not offered as an owner, and does not fail the section)
awk -F: 'NR == FNR { g[$3] = $1; next } ($3 >= 1000 || $1 == "nobody") && $1 != "root" && ($4 in g) && $1 ~ /^[a-z_][a-z0-9_-]*$/ && length($1) <= 32 { print "account=" $1 ":" $3 ":" $4 ":" g[$4] }' "$R/etc/group" "$R/etc/passwd" 2>/dev/null
if command -v exportfs >/dev/null 2>&1; then echo nfs-tools=1; else echo nfs-tools=0; fi
# nfsd is up when its threads run: towerOS mounts /proc/fs/nfsd at the first start of a boot and
# never unmounts it, so after a stop, or a start that failed past start_pre, it reads 0 threads
if command -v exportfs >/dev/null 2>&1 && [ "$(cat "$R/proc/fs/nfsd/threads" 2>/dev/null || echo 0)" -gt 0 ] 2>/dev/null; then echo nfs=1; else echo nfs=0; fi
echo "== smb"; cat "$R$1" 2>/dev/null
echo "== nfs"; cat "$R$2" 2>/dev/null
exit 0
`

func ArgvShareProbe(smbFile, nfsFile string) []string {
	return []string{"sh", "-c", probeScript, "towerui-probe", smbFile, nfsFile}
}

// ParseShareProbe fills sh (all but Records) from the probe's output.
func ParseShareProbe(b []byte, sh *Shares) error {
	head, rest, ok := strings.Cut(string(b), "== smb\n")
	if !ok {
		return errors.New("share probe: no smb marker")
	}
	smb, nfs, ok := strings.Cut(rest, "== nfs\n")
	if !ok {
		return errors.New("share probe: no nfs marker")
	}
	sh.SMBText, sh.NFSText = smb, nfs
	sh.Sections, sh.Users, sh.ImageUsers, sh.Accounts, sh.ImagePaths = nil, nil, nil, nil, map[string]string{}
	for _, line := range lines([]byte(head)) {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "smb-include":
			sh.SMBIncluded = v == "1"
		case "nfs-tools":
			sh.NFSTools = v == "1"
		case "nfs":
			sh.NFSServer = v == "1"
		case "section":
			sh.Sections = append(sh.Sections, v)
		case "imagepath":
			sec, path, ok := strings.Cut(v, ":")
			if !ok || sec == "" {
				return fmt.Errorf("share probe: %q", line)
			}
			sh.ImagePaths[sec] = path
		case "user":
			sh.Users = append(sh.Users, v)
		case "imageuser":
			sh.ImageUsers = append(sh.ImageUsers, v)
		case "account":
			f := strings.Split(v, ":")
			if len(f) != 4 {
				return fmt.Errorf("share probe: %q", line)
			}
			uid, err1 := strconv.Atoi(f[1])
			gid, err2 := strconv.Atoi(f[2])
			if err1 != nil || err2 != nil || !reShareUser.MatchString(f[0]) {
				return fmt.Errorf("share probe: %q", line)
			}
			sh.Accounts = append(sh.Accounts, Account{Name: f[0], UID: uid, GID: gid, Group: f[3]})
		default:
			return fmt.Errorf("share probe: %q", line)
		}
	}
	return nil
}

// fileHeader opens both rendered files (and is the header alone the NFS script falls back to).
const fileHeader = "# towerui writes this file from the towerui:share:* properties of the folder shares; do not edit.\n"

func renderSMB(b *strings.Builder, name, mp string, s SMBShare, acct *Account) {
	fmt.Fprintf(b, "[%s]\n\tpath = %s\n", name, mp)
	if s.Comment != "" {
		fmt.Fprintf(b, "\tcomment = %s\n", s.Comment)
	}
	if s.Hidden {
		b.WriteString("\tbrowseable = no\n")
	}
	fmt.Fprintf(b, "\tforce user = %s\n\tforce group = %s\n", acct.Name, acct.Group)
	switch s.Access {
	case "guest-rw":
		b.WriteString("\tguest ok = yes\n\tread only = no\n")
	case "guest-ro":
		b.WriteString("\tguest ok = yes\n\tread only = yes\n")
		if len(s.Users) > 0 {
			fmt.Fprintf(b, "\twrite list = %s\n", strings.Join(s.Users, " "))
		}
	case "users":
		// a user named as a reader too (set by hand) is a member once, and writes (write list)
		var members []string
		for _, u := range slices.Concat(s.Users, s.Readers) {
			if !slices.Contains(members, u) {
				members = append(members, u)
			}
		}
		if len(s.Readers) > 0 {
			fmt.Fprintf(b, "\tguest ok = no\n\tread only = yes\n\tvalid users = %s\n", strings.Join(members, " "))
			if len(s.Users) > 0 {
				fmt.Fprintf(b, "\twrite list = %s\n", strings.Join(s.Users, " "))
			}
		} else {
			fmt.Fprintf(b, "\tguest ok = no\n\tread only = no\n\tvalid users = %s\n", strings.Join(members, " "))
		}
	}
}

func renderNFS(b *strings.Builder, mp string, s NFSShare, acct *Account) {
	access := "ro"
	if s.RW {
		access = "rw"
	}
	b.WriteString(mp)
	for _, c := range UniqueClients(s.Clients) {
		fmt.Fprintf(b, " %s(%s,sync,no_subtree_check,all_squash,anonuid=%d,anongid=%d)", c, access, acct.UID, acct.GID)
	}
	b.WriteString("\n")
}

// ArgvSmbPasswd sets (adding when absent) a passdb entry; the password arrives twice on stdin
// (-s), never in argv.
func ArgvSmbPasswd(user string) []string { return []string{"smbpasswd", "-s", "-a", user} }

// ArgvSmbPasswdRemove deletes a passdb entry.
func ArgvSmbPasswdRemove(user string) []string { return []string{"smbpasswd", "-x", user} }

// SetSambaPassword sets user's Samba password under Tower's lock; the password goes to smbpasswd
// on stdin only, so no audit line or process list sees it.
func SetSambaPassword(ctx context.Context, r runner.Runner, user, password string) error {
	_, err := mutate(ctx, r, ArgvSmbPasswd(user), []byte(password+"\n"+password+"\n"))
	return err
}

// SharePaths are where the rendered files live on Tower.
type SharePaths struct{ SMB, NFS string }

// File is proto's rendered file ("smb" or "nfs").
func (p SharePaths) File(proto string) string {
	if proto == "smb" {
		return p.SMB
	}
	return p.NFS
}

var DefaultSharePaths = SharePaths{SMB: DefaultSMBFile, NFS: DefaultNFSFile}

// Text is the text the probe read of proto's rendered file ("smb" or "nfs"), as SharePaths.File
// names it.
func (sh *Shares) Text(proto string) string {
	if proto == "smb" {
		return sh.SMBText
	}
	return sh.NFSText
}

// InFile is true when proto's rendered file on Tower has the share name at folder, as renderSMB
// and renderNFS begin one.
func (sh *Shares) InFile(proto, name, folder string) bool {
	begin := "\n[" + name + "]\n\tpath = " + folder + "\n"
	if proto == "nfs" {
		begin = "\n\"" + folder + "\" "
	}
	return strings.Contains("\n"+sh.Text(proto), begin)
}
