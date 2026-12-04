package tower

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type Snapshot struct {
	Dataset, Name string
	Used, Refer   uint64
	Created       time.Time
}

// Full is "dataset@name".
func (s Snapshot) Full() string { return s.Dataset + "@" + s.Name }

type Dataset struct {
	Name, Mountpoint   string // Mountpoint "" for volumes, "none" and "legacy"
	Volume             bool   // a zvol, not a filesystem
	Mounted            bool   // the filesystem is mounted now (a mountpoint alone is a property: canmount=off, noauto, locked)
	MountedOn          string // where it is mounted now, from /proc/mounts (a legacy one too); "" when not mounted or unknown
	Used, Avail, Refer uint64
	Created            time.Time
	KeyStatus          string     // "" when not encrypted, else "available" or "unavailable"
	EncryptionRoot     string     // the dataset whose key this one uses; "" when not encrypted
	Snapshots          []Snapshot // oldest first, as zfs lists them
}

// Locked is true for an encrypted dataset whose key is not loaded.
func (d Dataset) Locked() bool { return d.KeyStatus == "unavailable" }

// ParseZfsList parses `zfs list -Hp -t filesystem,volume,snapshot -o name,used,avail,refer,creation,mountpoint,keystatus,encryptionroot,mounted`.
// zfs prints each dataset before its snapshots.
func ParseZfsList(b []byte) ([]Dataset, error) {
	var ds []Dataset
	idx := map[string]int{}
	for _, line := range lines(b) {
		f := strings.Split(line, "\t")
		if len(f) != 9 {
			return nil, fmt.Errorf("zfs list: %d fields in %q", len(f), line)
		}
		used, err := pu(f[1])
		if err != nil {
			return nil, fmt.Errorf("zfs list %s used: %w", f[0], err)
		}
		refer, err := pu(f[3])
		if err != nil {
			return nil, fmt.Errorf("zfs list %s refer: %w", f[0], err)
		}
		created, err := strconv.ParseInt(f[4], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("zfs list %s creation: %w", f[0], err)
		}
		if name, snap, ok := strings.Cut(f[0], "@"); ok {
			i, found := idx[name]
			if !found {
				return nil, fmt.Errorf("zfs list: snapshot %q before its dataset", f[0])
			}
			ds[i].Snapshots = append(ds[i].Snapshots, Snapshot{Dataset: name, Name: snap, Used: used, Refer: refer, Created: time.Unix(created, 0)})
			continue
		}
		d := Dataset{Name: f[0], Volume: f[5] == "-", Mounted: f[8] == "yes", Used: used, Refer: refer, Created: time.Unix(created, 0)}
		if f[2] != "-" {
			if d.Avail, err = pu(f[2]); err != nil {
				return nil, fmt.Errorf("zfs list %s avail: %w", f[0], err)
			}
		}
		if f[5] != "-" && f[5] != "none" && f[5] != "legacy" {
			d.Mountpoint = f[5]
		}
		if f[6] != "-" {
			d.KeyStatus, d.EncryptionRoot = f[6], f[7]
		}
		idx[d.Name] = len(ds)
		ds = append(ds, d)
	}
	return ds, nil
}

// ArgvMounts reads where each filesystem is mounted: a legacy dataset (towerOS's nvme/sys/*) has no
// mountpoint property to say it.
var ArgvMounts = []string{"cat", "/proc/mounts"}

// ParseMounts parses /proc/mounts into dataset → mount path, for the zfs entries; the kernel writes a
// space, tab, newline or backslash in either field as a three-digit octal escape (\040).
func ParseMounts(b []byte) (map[string]string, error) {
	m := map[string]string{}
	for _, line := range lines(b) {
		f := strings.Fields(line)
		if len(f) < 3 {
			return nil, fmt.Errorf("/proc/mounts: %d fields in %q", len(f), line)
		}
		if f[2] != "zfs" {
			continue
		}
		if name := unoctal(f[0]); m[name] == "" {
			m[name] = unoctal(f[1])
		}
	}
	return m, nil
}

// unoctal undoes /proc/mounts' \ooo escapes.
func unoctal(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
