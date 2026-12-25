package tower

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// A folder share is recorded as one ZFS user property per share, towerui:share:<key>, set locally
// on the dataset that holds the folder (its holder), <key> being the share's name in lower case
// (a user property name allows no capitals, and Samba compares names without case). A second
// property, towerui:sharemode:<key>, keeps the folder's mode from before a writable share made it
// 0777, so that unsharing puts it back. The pool is the record; the files on Tower are derived.
const (
	PropSharePrefix     = "towerui:share:"
	PropShareModePrefix = "towerui:sharemode:"

	maxFolderLen = 255
)

var reFolderChars = regexp.MustCompile(`^[A-Za-z0-9 /._()-]+$`)

// ShareKey is the property suffix for a share name: the name in lower case.
func ShareKey(name string) string { return strings.ToLower(name) }

// FolderShare is a parsed towerui:share:<key> value: one folder, one name, one owner, and the SMB
// and/or NFS settings it is served with.
type FolderShare struct {
	Name  string
	Path  string // the folder relative to its holder's mount point, "." for the holder's top
	Owner string // the account every write lands as, for both protocols; "" = DefaultOwner
	SMB   *SMBShare
	NFS   *NFSShare
}

// Writable is true when someone can write through either protocol.
func (s FolderShare) Writable() bool {
	return (s.SMB != nil && s.SMB.Writable()) || (s.NFS != nil && s.NFS.RW)
}

// String is the canonical property value; ParseShare reads it back to an equal share.
func (s FolderShare) String() string {
	v := "name=" + s.Name + " path=" + escapePath(s.Path)
	if s.Owner != "" {
		v += " owner=" + s.Owner
	}
	if s.SMB != nil {
		v += " smb=" + s.SMB.Access
		if len(s.SMB.Users) > 0 {
			v += " users=" + strings.Join(s.SMB.Users, ";")
		}
		if len(s.SMB.Readers) > 0 {
			v += " readers=" + strings.Join(s.SMB.Readers, ";")
		}
		if s.SMB.Comment != "" {
			v += " comment=" + url.QueryEscape(s.SMB.Comment)
		}
		if s.SMB.Hidden {
			v += " browseable=no"
		}
	}
	if s.NFS != nil {
		access := "ro"
		if s.NFS.RW {
			access = "rw"
		}
		v += " nfs=" + access + " clients=" + strings.Join(s.NFS.Clients, ";")
	}
	return v
}

// escapePath escapes each component of a relative path and keeps the slashes between them, so a
// nested folder reads path=New/Sub%20a in the property.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// checkComponents refuses what a folder's components may not hold: an empty, "." or ".."
// component, a character outside the set both file formats take, a leading or trailing space.
func checkComponents(parts []string) error {
	for _, c := range parts {
		switch {
		case c == "" || c == "." || c == "..":
			return fmt.Errorf("%q has an empty, . or .. component", strings.Join(parts, "/"))
		case !reFolderChars.MatchString(c):
			return fmt.Errorf("component %q: letters, digits, spaces and . _ ( ) - only", c)
		case strings.HasPrefix(c, " ") || strings.HasSuffix(c, " "):
			return fmt.Errorf("component %q starts or ends with a space", c)
		}
	}
	return nil
}

// ParseShare parses a towerui:share:<key> value.
func ParseShare(v string) (FolderShare, error) {
	var s FolderShare
	m, err := tokens(v)
	if err != nil {
		return s, err
	}
	if err := unknownKeys(m, "name", "path", "owner", "smb", "users", "readers", "comment", "browseable", "nfs", "clients"); err != nil {
		return s, err
	}
	s.Name, s.Owner = m["name"], m["owner"]
	if s.Name == "" {
		return s, errors.New("name is missing")
	}
	if !reShareName.MatchString(s.Name) {
		return s, fmt.Errorf("share name %q: letters, digits, . _ - only, 80 at most, starting with a letter or digit", s.Name)
	}
	switch strings.ToLower(s.Name) {
	case "global", "homes", "printers":
		return s, fmt.Errorf("share name %q is reserved by Samba", s.Name)
	}
	if err := ValidOwner(s.Owner); err != nil {
		return s, err
	}
	s.Path = "."
	if p, ok := m["path"]; ok {
		if s.Path, err = url.PathUnescape(p); err != nil {
			return s, fmt.Errorf("path %q: %w", p, err)
		}
		if s.Path != "." {
			if err := checkComponents(strings.Split(s.Path, "/")); err != nil {
				return s, err
			}
		}
	}
	if m["smb"] == "" && m["nfs"] == "" {
		return s, errors.New("smb or nfs is needed")
	}
	if m["smb"] != "" {
		if s.SMB, err = parseSMB(m); err != nil {
			return s, err
		}
	} else {
		for _, k := range []string{"users", "readers", "comment", "browseable"} {
			if _, ok := m[k]; ok {
				return s, fmt.Errorf("%s goes with smb", k)
			}
		}
	}
	if m["nfs"] != "" {
		if m["nfs"] != "ro" && m["nfs"] != "rw" {
			return s, fmt.Errorf("nfs %q: ro or rw", m["nfs"])
		}
		if m["clients"] == "" {
			return s, errors.New("clients is missing")
		}
		n := &NFSShare{Clients: strings.Split(m["clients"], ";"), RW: m["nfs"] == "rw"}
		for _, c := range n.Clients {
			if err := ValidClient(c); err != nil {
				return s, err
			}
		}
		s.NFS = n
	} else if _, ok := m["clients"]; ok {
		return s, errors.New("clients goes with nfs")
	}
	return s, nil
}

// ValidFolder checks a folder's shape: absolute, under /mnt/hdd or /mnt/nvme, 255 bytes at most,
// no component that is empty, "." or "..", no character either file format cannot take unquoted,
// no component with a leading or trailing space. The pool roots themselves pass: the policy
// refuses them for the mounts they contain.
func ValidFolder(path string) error {
	if len(path) > maxFolderLen {
		return fmt.Errorf("folder is %d bytes, %d at most", len(path), maxFolderLen)
	}
	var rest string
	switch {
	case path == "/mnt/hdd" || path == "/mnt/nvme":
		return nil
	case strings.HasPrefix(path, "/mnt/hdd/"):
		rest = path[len("/mnt/hdd/"):]
	case strings.HasPrefix(path, "/mnt/nvme/"):
		rest = path[len("/mnt/nvme/"):]
	default:
		return fmt.Errorf("folder %q: an absolute path under /mnt/hdd or /mnt/nvme", path)
	}
	return checkComponents(strings.Split(rest, "/"))
}

// ShareRecord is one towerui:share:<key> property as read from the pool, with the folder it
// resolves to now.
type ShareRecord struct {
	Holder  string // the dataset carrying the property
	Key     string
	Value   string // the raw property text
	Mode    string // the kept mode (towerui:sharemode:<key>), "" when none
	Folder  string // absolute; "" when Value does not parse or the holder has no mount point
	Missing bool   // the folder does not exist on Tower now
}

// Name is the share's name as its record gives it, else its key, for a record that does not parse.
func (r ShareRecord) Name() string {
	if s, err := ParseShare(r.Value); err == nil {
		return s.Name
	}
	return r.Key
}

// ArgvShareRecords reads every local user property in one go; ParseShareRecords keeps the share ones.
var ArgvShareRecords = []string{"zfs", "get", "-H", "-s", "local", "-t", "filesystem", "-o", "name,property,value", "all"}

// ParseShareRecords parses ArgvShareRecords' output: the lines of the two prefixes, the mode
// joined onto its share by holder and key (a mode without a share is dropped), sorted by key.
// Folder is left empty; State.ResolveFolders fills it. The read takes every local property, so a
// line without three fields (a value with a newline splits into such lines) is skipped unless it
// names one of the two prefixes: a malformed record fails the read rather than vanishing.
func ParseShareRecords(b []byte) ([]ShareRecord, error) {
	type hk struct{ holder, key string }
	idx := map[hk]int{}
	modes := map[hk]string{}
	var recs []ShareRecord
	for _, line := range lines(b) {
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 {
			if len(f) == 2 && (strings.HasPrefix(f[1], PropSharePrefix) || strings.HasPrefix(f[1], PropShareModePrefix)) {
				return nil, fmt.Errorf("zfs get: %d fields in %q", len(f), line)
			}
			continue
		}
		if key, ok := strings.CutPrefix(f[1], PropSharePrefix); ok {
			idx[hk{f[0], key}] = len(recs)
			recs = append(recs, ShareRecord{Holder: f[0], Key: key, Value: f[2]})
		} else if key, ok := strings.CutPrefix(f[1], PropShareModePrefix); ok {
			modes[hk{f[0], key}] = f[2]
		}
	}
	for k, mode := range modes {
		if i, ok := idx[k]; ok {
			recs[i].Mode = mode
		}
	}
	sortRecords(recs)
	return recs, nil
}

// sortRecords orders records as the read and every render list them: by key, then holder.
func sortRecords(recs []ShareRecord) {
	slices.SortStableFunc(recs, func(a, b ShareRecord) int {
		return cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.Holder, b.Holder))
	})
}

// MountBase is where the dataset name is mounted, else where its mountpoint property would mount
// it, without a trailing slash: the base a share's path= resolves against. "" when the dataset is
// unknown or has no absolute mount point (none, legacy, "-").
func (st *State) MountBase(name string) string {
	d := st.Dataset(name)
	if d == nil {
		return ""
	}
	base := d.MountedOn
	if base == "" {
		base = d.Mountpoint
	}
	if !strings.HasPrefix(base, "/") {
		return ""
	}
	return strings.TrimSuffix(base, "/")
}

// ResolveFolders fills each record's Folder: its holder's MountBase plus the value's path=. A
// value that does not parse, or a holder with no mount point at all, leaves it empty.
func (st *State) ResolveFolders() {
	for i := range st.Shares.Records {
		r := &st.Shares.Records[i]
		r.Folder = ""
		s, err := ParseShare(r.Value)
		base := st.MountBase(r.Holder)
		if err != nil || base == "" {
			continue
		}
		if s.Path == "." {
			r.Folder = base
		} else {
			r.Folder = base + "/" + s.Path
		}
	}
}

// HolderOf is the mounted filesystem whose mount point is folder or its nearest parent (the
// longest, on a path-component boundary), or nil when none is.
func (st *State) HolderOf(folder string) *Dataset {
	var best *Dataset
	for i := range st.Datasets {
		d := &st.Datasets[i]
		mp := strings.TrimSuffix(d.MountedOn, "/")
		if d.Volume || mp == "" || !Within(folder, mp) {
			continue
		}
		if best == nil || len(mp) > len(strings.TrimSuffix(best.MountedOn, "/")) {
			best = d
		}
	}
	return best
}

// MountInside names a filesystem whose mount point, where it is mounted or where its mountpoint
// property would put it, lies strictly below folder; "" when none does. SMB walks into nested
// mounts, and a dataset that is locked or not mounted yet could be mounted there later. So a
// dataset with canmount=off or noauto whose mountpoint property lies below folder counts too, on
// purpose: it is a dataset that could appear inside the shared folder.
func (st *State) MountInside(folder string) string {
	below := strings.TrimSuffix(folder, "/") + "/"
	for _, d := range st.Datasets {
		if d.Volume {
			continue
		}
		for _, p := range []string{d.MountedOn, d.Mountpoint} {
			if strings.HasPrefix(p, below) {
				return d.Name
			}
		}
	}
	return ""
}

// The flags ShareFlag gives. The Shares tab shows them as the row's tag; the policy and the web
// compare a flag against these, never against its text.
const (
	FlagUnreadable = "unreadable"
	FlagNotMounted = "dataset not mounted"
	FlagMoved      = "on another dataset now"
	FlagBadFolder  = "folder cannot be shared"
	FlagMissing    = "folder missing"
	FlagContains   = "contains another dataset"
)

// ShareFlag says why a recorded share is not served, "" when it is. The first that applies:
// unreadable (the value does not parse), dataset not mounted, on another dataset now (a dataset
// mounted there since holds the folder), folder cannot be shared (ValidFolder refuses it: the
// holder's mount point was changed), folder missing, contains another dataset. The holder is
// tested before the folder: a dataset mounted over the path has a new, empty top that lacks the
// folder, and "folder missing" would hide it (and offer a save that makes the folder on that
// dataset; final review I2).
func (st *State) ShareFlag(r ShareRecord) string {
	if _, err := ParseShare(r.Value); err != nil {
		return FlagUnreadable
	}
	if d := st.Dataset(r.Holder); d == nil || !d.Mounted {
		return FlagNotMounted
	}
	if h := st.HolderOf(r.Folder); h == nil || h.Name != r.Holder {
		return FlagMoved
	}
	if ValidFolder(r.Folder) != nil {
		return FlagBadFolder
	}
	if r.Missing {
		return FlagMissing
	}
	if st.MountInside(r.Folder) != "" {
		return FlagContains
	}
	return ""
}
