// Package tower is the only code that builds commands for Tower and parses what they print.
package tower

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	vmRe     = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9 ._-]{0,62}[A-Za-z0-9._-])?$`)
	dsPartRe = regexp.MustCompile(`^[A-Za-z0-9._](?:[A-Za-z0-9 ._:-]{0,126}[A-Za-z0-9._:-])?$`)
	snapRe   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)
	poolRe   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	keyRe    = regexp.MustCompile(`^[a-z0-9:._-]{1,241}$`) // what zfs takes after "towerui:share:"
	updateRe = regexp.MustCompile(`^toweros-[0-9]{8}\.[0-9]+$`)
)

func ValidVM(s string) error {
	if !vmRe.MatchString(s) {
		return fmt.Errorf("invalid VM name %q", s)
	}
	return nil
}

// virshTakes is true for a name virsh does not look up as one. It finds a domain by ID, any number
// (that of a running VM), then by UUID, 32 hex digits spaced to 36 characters with dashes or spaces
// (libvirt's parser takes either), and only then by name.
func virshTakes(name string) bool {
	if strings.Trim(name, "0123456789") == "" {
		return true
	}
	return len(name) == 36 && hex32Re.MatchString(strings.NewReplacer("-", "", " ", "").Replace(name))
}

var hex32Re = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)

// VirshName refuses the name of a VM no command can be trusted to reach: virsh would act on the VM
// that has that ID or UUID, when there is one. It says how to reach this one on Tower, by its UUID
// ("" when it could not be read).
func VirshName(name, uuid string) error {
	if !virshTakes(name) {
		return nil
	}
	where := ""
	if uuid == "" {
		uuid, where = "UUID", " (virsh list --all --uuid --name shows it)"
	}
	return fmt.Errorf("virsh takes the name %q for the ID or the UUID of a VM, so a command could act on another VM. On Tower, its UUID reaches it%s: virsh shutdown %s (or virsh destroy %[3]s, which forces it off), and once it is shut off, virsh domrename %[3]s NEW-NAME. Its disk stays where it is, so towerui will start the renamed VM but not delete or copy it", name, where, uuid)
}

func ValidDataset(s string) error {
	parts := strings.Split(s, "/")
	if parts[0] != "nvme" && parts[0] != "hdd" {
		return fmt.Errorf("invalid dataset %q", s)
	}
	for _, p := range parts[1:] {
		if p == "." || p == ".." || !dsPartRe.MatchString(p) {
			return fmt.Errorf("invalid dataset %q", s)
		}
	}
	return nil
}

// ValidShareHolder is ValidDataset on any pool: a share's record set by hand on a pool towerui does
// not manage can still be unshared.
func ValidShareHolder(s string) error {
	for p := range strings.SplitSeq(s, "/") {
		if p == "." || p == ".." || !dsPartRe.MatchString(p) {
			return fmt.Errorf("invalid dataset %q", s)
		}
	}
	return nil
}

func ValidShareKey(s string) error {
	if !keyRe.MatchString(s) {
		return fmt.Errorf("invalid share key %q", s)
	}
	return nil
}

func ValidSnapshot(s string) error {
	if !snapRe.MatchString(s) {
		return fmt.Errorf("invalid snapshot name %q", s)
	}
	return nil
}

func ValidPool(s string) error {
	if !poolRe.MatchString(s) {
		return fmt.Errorf("invalid pool name %q", s)
	}
	return nil
}

func ValidUpdateID(s string) error {
	if !updateRe.MatchString(s) {
		return fmt.Errorf("invalid towerOS id %q", s)
	}
	return nil
}

// newVMRe is the rule for names towerui creates: no spaces, since the name becomes a zvol path and
// a udev device name. Existing names with spaces (Desktop 11) stay valid through ValidVM.
var newVMRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func ValidNewVM(s string) error {
	if !newVMRe.MatchString(s) {
		return fmt.Errorf("invalid VM name %q (letters, digits, . _ -; no spaces; 64 at most)", s)
	}
	if s == "new" {
		return fmt.Errorf("invalid VM name %q: it is the New VM page's path", s)
	}
	if virshTakes(s) {
		return fmt.Errorf("invalid VM name %q: virsh would take it for the ID or the UUID of a VM", s)
	}
	return nil
}

// newDSPartRe is the rule for one component of a dataset name towerui creates: no spaces and no
// colon, so the name is also a plain mount path. Existing names stay valid through ValidDataset.
var newDSPartRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidNewDatasetPart checks the last component of a dataset towerui is about to create.
func ValidNewDatasetPart(s string) error {
	if s == "." || s == ".." || !newDSPartRe.MatchString(s) {
		return fmt.Errorf("invalid dataset name %q (letters, digits, . _ -; no spaces; 64 at most)", s)
	}
	return nil
}

// The layout of a towerui-made VM on Tower (vm-zvol.sh's).
func VMDataset(name string) string { return "nvme/vms/" + name }
func VMZvol(name string) string    { return VMDataset(name) + "/disk0" }
func VMZvolDev(name string) string { return "/dev/zvol/" + strings.ReplaceAll(VMZvol(name), " ", "+") }
func VMDir(name string) string     { return "/mnt/nvme/vms/" + name }
func NVRAMPath(name string) string { return "/etc/libvirt/qemu/nvram/" + name + "_VARS.fd" }

// UUIDRe is a UUID as libvirt writes one and NewUUID makes one: lowercase hex in 8-4-4-4-12.
var UUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// TPMStateDir is where libvirt keeps the swtpm state of the domain with this UUID, "" for a UUID
// not in libvirt's form, so that no path is ever made of anything else.
func TPMStateDir(uuid string) string {
	if !UUIDRe.MatchString(uuid) {
		return ""
	}
	return "/var/lib/libvirt/swtpm/" + uuid
}

var isoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*\.iso$`)

func ArgvListISOs(dir string) []string { return []string{"ls", "-1", dir} }

// ParseISOs keeps the plain .iso file names of an `ls -1` listing, sorted; skipped is the ISOs it
// leaves out for another character in their name (a space, a parenthesis) or an ending in capitals.
func ParseISOs(b []byte) (isos, skipped []string) {
	for _, l := range lines(b) {
		switch l = strings.TrimSpace(l); {
		case isoRe.MatchString(l):
			isos = append(isos, l)
		case strings.HasSuffix(strings.ToLower(l), ".iso"):
			skipped = append(skipped, l)
		}
	}
	slices.Sort(isos)
	slices.Sort(skipped)
	return isos, skipped
}

// NewUUID is a random (version 4) UUID for a new domain.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var uuidLineRe = regexp.MustCompile(`(?m)^\s*<uuid>([^<]+)</uuid>`)

// DomainUUID is the <uuid> of a domain XML, "" when it has none.
func DomainUUID(xml string) string {
	if m := uuidLineRe.FindStringSubmatch(xml); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}
