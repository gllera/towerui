package tower_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
	"github.com/gllera/towerui/internal/tower"
)

// stubRoot sets up a fake Tower under a temp dir: stub virsh/zfs/udevadm on PATH, TOWERUI_R as the
// path root, STUB_LOG for the call log, the pools and hdd/tank and hdd/studio as the only mount
// points (addMount adds to the kernel's own list of them). It returns the root and a reader of the log.
func stubRoot(t *testing.T) (root string, calls func() string) {
	t.Helper()
	root = t.TempDir()
	stubs, err := filepath.Abs("testdata/stubs")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubs+":"+os.Getenv("PATH"))
	t.Setenv("TOWERUI_R", root)
	t.Setenv("TOWERUI_RETRY_SLEEP", "0")
	log := filepath.Join(root, "calls.log")
	t.Setenv("STUB_LOG", log)
	t.Setenv("STUB_DOMAINS", "")
	t.Setenv("STUB_DATASETS", "nvme/vms") // Tower's VMs' tree; a fresh towerOS has none
	t.Setenv("STUB_FAIL", "")
	t.Setenv("STUB_FAIL_ONCE", "")
	t.Setenv("STUB_XML", "")
	t.Setenv("STUB_MOUNTPOINTS", "/mnt/hdd|/mnt/nvme|/mnt/hdd/tank|/mnt/hdd/studio") // the pools and the holders the share tests use
	t.Setenv("STUB_HOOK", "")
	mustWrite(t, filepath.Join(root, "proc/self/mountinfo"), "1 1 0:2 / / rw - rootfs none rw\n")
	mustWrite(t, filepath.Join(root, "usr/share/OVMF/OVMF_VARS.fd"), "VARS-TEMPLATE")
	if err := os.MkdirAll(filepath.Join(root, "etc/libvirt/qemu/nvram"), 0o700); err != nil { // libvirt's, exists on Tower
		t.Fatal(err)
	}
	return root, func() string { b, _ := os.ReadFile(log); return string(b) }
}

// mountLine is the line of /proc/self/mountinfo for source (its folder dir, "/" for all of it) mounted at
// at, below the fake Tower's root: the kernel writes a space in either as \040.
func mountLine(t *testing.T, root, source, dir, at string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	esc := func(s string) string { return strings.ReplaceAll(s, " ", `\040`) }
	return "99 25 0:51 " + esc(dir) + " " + root + "/" + esc(at) + " rw,relatime shared:9 - zfs " + esc(source) + " rw,xattr,posixacl\n"
}

// addMount mounts source at at on the fake Tower, a folder with one file in it.
func addMount(t *testing.T, root, source, dir, at string) {
	t.Helper()
	mustWrite(t, filepath.Join(root, at, "film.mkv"), "precious")
	f, err := os.OpenFile(filepath.Join(root, "proc/self/mountinfo"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(mountLine(t, root, source, dir, at)); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) (string, os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	fi, _ := os.Stat(path)
	return string(b), fi.Mode().Perm()
}

// inOrder checks that each needle occurs in hay after the previous one.
func inOrder(t *testing.T, hay string, needles ...string) {
	t.Helper()
	pos := 0
	for _, n := range needles {
		i := strings.Index(hay[pos:], n)
		if i < 0 {
			t.Fatalf("missing %q after position %d in:\n%s", n, pos, hay)
		}
		pos += i + len(n)
	}
}

const blankXML = "<domain type='kvm'>\n  <name>ui-test</name>\n  <memory unit='GiB'>1</memory>\n</domain>\n"

func TestArgvCreateVMShape(t *testing.T) {
	c := tower.CreateSpec{Name: "ui-test", Bytes: 1 << 30, Encrypt: true, ISO: "/mnt/hdd/isos/u.iso", XML: blankXML, Passphrase: "hunter2"}
	argv := tower.ArgvCreateVM(c)
	if argv[0] != "sh" || argv[1] != "-c" || argv[3] != "towerui-create" || !slices.Equal(argv[4:], []string{"ui-test", "1073741824", "1", "/mnt/hdd/isos/u.iso", "new"}) {
		t.Fatalf("argv %q", argv)
	}
	if argv := tower.ArgvCreateVM(tower.CreateSpec{Name: "gw", Existing: true, XML: blankXML}); !slices.Equal(argv[4:], []string{"gw", "0", "0", "", "existing"}) {
		t.Fatalf("existing disk argv %q", argv[4:])
	}
	for _, a := range argv {
		if strings.Contains(a, "hunter2") || strings.Contains(a, "<domain") {
			t.Fatalf("secret or XML in argv: %q", a)
		}
	}
	if got := string(tower.CreateStdin(c)); got != "hunter2\n"+blankXML {
		t.Fatalf("stdin %q", got)
	}
	c.Encrypt = false
	if got := string(tower.CreateStdin(c)); got != blankXML || tower.ArgvCreateVM(c)[6] != "0" {
		t.Fatalf("plain stdin %q argv %q", got, tower.ArgvCreateVM(c))
	}
}

func runCreate(t *testing.T, root string, c tower.CreateSpec) (runner.Result, error) {
	t.Helper()
	mustWrite(t, filepath.Join(root, "dev/zvol/nvme/vms", c.Name, "disk0"), "")
	return runner.Local{}.Run(context.Background(), tower.ArgvCreateVM(c), tower.CreateStdin(c))
}

func TestCreateScriptLocally(t *testing.T) {
	root, calls := stubRoot(t)
	res, err := runCreate(t, root, tower.CreateSpec{Name: "ui-test", Bytes: 1 << 30, XML: blankXML})
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	inOrder(t, calls(),
		"virsh dominfo ui-test", "zfs list -H -o name nvme/vms/ui-test",
		"zfs create -o toweros:new=", " nvme/vms/ui-test\n",
		"zfs create -s -V 1073741824 -o volblocksize=16K -o compression=lz4 nvme/vms/ui-test/disk0\n",
		"udevadm settle", "virsh define "+root+"/mnt/nvme/vms/ui-test/create.xml\n")
	if xml, mode := readFile(t, filepath.Join(root, "mnt/nvme/vms/ui-test/create.xml")); xml != blankXML || mode != 0o600 {
		t.Fatalf("create.xml %q %o", xml, mode)
	}
	if nv, mode := readFile(t, filepath.Join(root, "etc/libvirt/qemu/nvram/ui-test_VARS.fd")); nv != "VARS-TEMPLATE" || mode != 0o600 {
		t.Fatalf("nvram %q %o", nv, mode)
	}
	log, _ := readFile(t, filepath.Join(root, "var/log/toweros/vm-zvol.log"))
	if !strings.Contains(log, " ui-test CREATED ") || !strings.Contains(log, "enc=0") || strings.Count(log, "\n") != 1 {
		t.Fatalf("log %q", log)
	}
}

func TestCreateScriptEncrypted(t *testing.T) {
	root, calls := stubRoot(t)
	res, err := runCreate(t, root, tower.CreateSpec{Name: "ui-test", Bytes: 1 << 30, Encrypt: true, XML: blankXML, Passphrase: "pw"})
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	c := calls()
	inOrder(t, c, "-o compression=lz4 -o encryption=aes-256-gcm -o keyformat=passphrase -o keylocation=file://"+root+"/run/towerui.key.",
		" nvme/vms/ui-test/disk0\n", "zfs set keylocation=prompt nvme/vms/ui-test/disk0\n", "virsh define")
	if left, _ := filepath.Glob(filepath.Join(root, "run", "towerui.key.*")); len(left) != 0 {
		t.Fatalf("key file left: %v", left)
	}
	if strings.Contains(c, "pw") {
		t.Fatalf("passphrase in a command line:\n%s", c)
	}
}

// A fresh towerOS has no nvme/vms and no NVRAM directory: the first VM makes nvme/vms, not mounted
// itself, before its own dataset (it stays if that VM fails), and the directory, libvirt's
// private; a Tower that has them gets nothing more.
func TestCreateScriptMakesTheVMsTree(t *testing.T) {
	spec := tower.CreateSpec{Name: "ui-test", Bytes: 1 << 30, XML: blankXML}
	root, calls := stubRoot(t)
	t.Setenv("STUB_DATASETS", "")
	nvdir := filepath.Join(root, "etc/libvirt/qemu/nvram")
	if err := os.Remove(nvdir); err != nil {
		t.Fatal(err)
	}
	if res, err := runCreate(t, root, spec); err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	if fi, err := os.Stat(nvdir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("nvram directory: %v %v", fi, err)
	}
	if nv, mode := readFile(t, filepath.Join(nvdir, "ui-test_VARS.fd")); nv != "VARS-TEMPLATE" || mode != 0o600 {
		t.Fatalf("nvram %q %o", nv, mode)
	}
	inOrder(t, calls(), "zfs list -H -o name nvme/vms\n", "zfs create -o canmount=off nvme/vms\n",
		"zfs create -o toweros:new=", " nvme/vms/ui-test\n", "virsh define")
	log, _ := readFile(t, filepath.Join(root, "var/log/toweros/vm-zvol.log"))
	if !strings.Contains(log, " nvme/vms CREATED canmount=off, for ui-test\n") || !strings.Contains(log, " ui-test CREATED ") {
		t.Fatalf("log %q", log)
	}

	root, calls = stubRoot(t) // Tower's own, with nvme/vms
	if res, err := runCreate(t, root, spec); err != nil || res.Exit != 0 || strings.Contains(calls(), "canmount=off") {
		t.Fatalf("exit %d err %v calls %s", res.Exit, err, calls())
	}

	root, calls = stubRoot(t)
	t.Setenv("STUB_DATASETS", "")
	t.Setenv("STUB_FAIL", "zfs:create:nvme/vms")
	res, _ := runCreate(t, root, spec)
	if res.Exit != 1 || !strings.HasSuffix(strings.TrimSpace(string(res.Stderr)), "FAILED: zfs create nvme/vms; undone: nothing created") ||
		strings.Contains(calls(), "toweros:new") || strings.Contains(calls(), "zfs destroy") {
		t.Fatalf("exit %d stderr %q calls %s", res.Exit, res.Stderr, calls())
	}
}

func TestCreateScriptRefuses(t *testing.T) {
	root, calls := stubRoot(t)
	spec := tower.CreateSpec{Name: "ui-test", Bytes: 1 << 30, XML: blankXML}
	t.Setenv("STUB_DOMAINS", "puck|ui-test")
	res, _ := runCreate(t, root, spec)
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: a domain 'ui-test' exists") || strings.Contains(calls(), "zfs create") {
		t.Fatalf("domain exists: exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
	t.Setenv("STUB_DOMAINS", "")
	t.Setenv("STUB_DATASETS", "nvme/vms/ui-test")
	if res, _ = runCreate(t, root, spec); res.Exit != 2 || !strings.Contains(string(res.Stderr), "nvme/vms/ui-test exists") {
		t.Fatalf("dataset exists: exit %d stderr %s", res.Exit, res.Stderr)
	}
	t.Setenv("STUB_DATASETS", "")
	spec.ISO = "/mnt/hdd/isos/missing.iso"
	if res, _ = runCreate(t, root, spec); res.Exit != 2 || !strings.Contains(string(res.Stderr), "no ISO /mnt/hdd/isos/missing.iso") {
		t.Fatalf("missing iso: exit %d stderr %s", res.Exit, res.Stderr)
	}
	if strings.Contains(calls(), "zfs create") {
		t.Fatalf("a refusal wrote something: %s", calls())
	}
}

// existingDisk is the stub root with the disk Restore made, nvme/vms/gw/disk0, its dataset mounted.
func existingDisk(t *testing.T) (root string, calls func() string, spec tower.CreateSpec) {
	t.Helper()
	root, calls = stubRoot(t)
	t.Setenv("STUB_DATASETS", "nvme/vms|nvme/vms/gw|nvme/vms/gw/disk0")
	if err := os.MkdirAll(filepath.Join(root, "mnt/nvme/vms/gw"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root, calls, tower.CreateSpec{Name: "gw", Existing: true, XML: strings.Replace(blankXML, "ui-test", "gw", 1)}
}

// On the disk already there, the create script makes nothing in zfs: it checks the disk is a
// zvol, waits for its device (an unlocked one has it), and defines the VM.
func TestCreateScriptOnAnExistingDisk(t *testing.T) {
	root, calls, spec := existingDisk(t)
	res, err := runCreate(t, root, spec)
	if err != nil || res.Exit != 0 || !strings.Contains(string(res.Stdout), "DONE: 'gw' defined on nvme/vms/gw/disk0") {
		t.Fatalf("exit %d err %v stdout %q stderr %q", res.Exit, err, res.Stdout, res.Stderr)
	}
	c := calls()
	inOrder(t, c, "virsh dominfo gw\n", "zfs list -H -o name nvme/vms/gw/disk0\n", "zfs get -H -o value type nvme/vms/gw/disk0\n",
		"udevadm settle", "virsh define "+root+"/mnt/nvme/vms/gw/create.xml\n")
	if strings.Contains(c, "zfs create") || strings.Contains(c, "destroy") {
		t.Fatalf("calls:\n%s", c)
	}
	if log, _ := readFile(t, filepath.Join(root, "var/log/toweros/vm-zvol.log")); !strings.Contains(log, "gw CREATED on its existing disk nvme/vms/gw/disk0") {
		t.Fatalf("log %q", log)
	}
}

// A locked disk (an encrypted copy, its key not loaded) has no device node until Unlock; libvirt
// defines the VM without opening it, so the script does not wait for one.
func TestCreateScriptOnALockedDisk(t *testing.T) {
	root, calls, spec := existingDisk(t)
	t.Setenv("STUB_TREE", "nvme/vms/gw/disk0\tnvme/vms/gw/disk0\tunavailable\t-\n")
	if res, _ := runCreate(t, root, spec); res.Exit != 0 || strings.Contains(calls(), "udevadm") || !strings.Contains(calls(), "virsh define") {
		t.Fatalf("exit %d stderr %q calls:\n%s", res.Exit, res.Stderr, calls())
	}
}

// The script refuses an existing disk that is not there, not a zvol, or already holds a create.xml,
// and a passphrase for it: the disk keeps its own encryption. A refusal writes nothing.
func TestCreateScriptOnAnExistingDiskRefuses(t *testing.T) {
	root, calls, spec := existingDisk(t)
	t.Setenv("STUB_DATASETS", "nvme/vms|nvme/vms/gw")
	if res, _ := runCreate(t, root, spec); res.Exit != 2 || strings.TrimSpace(string(res.Stderr)) != "REFUSED: no nvme/vms/gw/disk0" {
		t.Fatalf("no disk: exit %d stderr %q", res.Exit, res.Stderr)
	}
	t.Setenv("STUB_DATASETS", "nvme/vms|nvme/vms/gw|nvme/vms/gw/disk0")
	t.Setenv("STUB_TYPE", "filesystem")
	if res, _ := runCreate(t, root, spec); res.Exit != 2 || strings.TrimSpace(string(res.Stderr)) != "REFUSED: nvme/vms/gw/disk0 is not a zvol" {
		t.Fatalf("a filesystem: exit %d stderr %q", res.Exit, res.Stderr)
	}
	t.Setenv("STUB_TYPE", "")
	enc := spec
	enc.Encrypt, enc.Passphrase = true, "pw-secret"
	if res, _ := runCreate(t, root, enc); res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: an existing disk keeps its own encryption") {
		t.Fatalf("encrypt: exit %d stderr %q", res.Exit, res.Stderr)
	}
	mustWrite(t, filepath.Join(root, "mnt/nvme/vms/gw/create.xml"), "old")
	if res, _ := runCreate(t, root, spec); res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: "+root+"/mnt/nvme/vms/gw/create.xml exists") {
		t.Fatalf("create.xml: exit %d stderr %q", res.Exit, res.Stderr)
	}
	if c := calls(); strings.Contains(c, "virsh define") {
		t.Fatalf("a refusal defined something:\n%s", c)
	}
}

// Undone, a create on an existing disk keeps the disk and its dataset: it removes only what it
// wrote, the create.xml and the NVRAM file.
func TestCreateScriptOnAnExistingDiskUndo(t *testing.T) {
	root, calls, spec := existingDisk(t)
	t.Setenv("STUB_FAIL", "virsh:define")
	res, _ := runCreate(t, root, spec)
	if res.Exit != 1 || strings.TrimSpace(string(res.Stderr)) != "FAILED: virsh define: stub: virsh define failed; undone: nothing defined, nvme/vms/gw/disk0 kept" {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if strings.Contains(calls(), "destroy") {
		t.Fatalf("calls:\n%s", calls())
	}
	for _, gone := range []string{"mnt/nvme/vms/gw/create.xml", "etc/libvirt/qemu/nvram/gw_VARS.fd"} {
		if _, err := os.Stat(filepath.Join(root, gone)); err == nil {
			t.Errorf("%s left behind", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "mnt/nvme/vms/gw")); err != nil {
		t.Fatalf("the disk's dataset directory was removed: %v", err)
	}
}

// An undo that finds the VM defined undefines it with its NVRAM file but never --tpm: a VM never
// started has no vTPM state of its own, and the state under a kept <uuid> is the operator's,
// restored to bring the VM back.
func TestCreateScriptUndoKeepsTPMState(t *testing.T) {
	root, calls := stubRoot(t)
	// libvirt defined it, yet the define reports a failure
	t.Setenv("STUB_HOOK", "zfs:create")
	t.Setenv("STUB_HOOK_CMD", `: > "$STUB_LOG.defined.ui-test"`)
	t.Setenv("STUB_FAIL", "virsh:define")
	res, _ := runCreate(t, root, tower.CreateSpec{Name: "ui-test", Bytes: 1 << 30, XML: blankXML})
	if res.Exit != 1 || !strings.Contains(calls(), "virsh undefine --nvram ui-test\n") || strings.Contains(calls(), "--tpm") {
		t.Fatalf("exit %d stderr %q calls:\n%s", res.Exit, res.Stderr, calls())
	}
}

func TestCreateScriptUndo(t *testing.T) {
	root, calls := stubRoot(t)
	spec := tower.CreateSpec{Name: "ui-test", Bytes: 1 << 30, XML: blankXML}
	t.Setenv("STUB_FAIL", "virsh:define")
	res, _ := runCreate(t, root, spec)
	// as with real libvirt, the domain was never defined: no undefine is attempted, and the report says what was undone
	if res.Exit != 1 || strings.TrimSpace(string(res.Stderr)) != "FAILED: virsh define: stub: virsh define failed; undone: nothing defined, nvme/vms/ui-test destroyed" {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "virsh define", "zfs destroy -r nvme/vms/ui-test\n")
	if strings.Contains(calls(), "undefine") {
		t.Fatalf("undefine of a never-defined domain:\n%s", calls())
	}
	if _, err := os.Stat(filepath.Join(root, "etc/libvirt/qemu/nvram/ui-test_VARS.fd")); err == nil {
		t.Fatal("nvram file left behind")
	}
	log, _ := readFile(t, filepath.Join(root, "var/log/toweros/vm-zvol.log"))
	if !strings.Contains(log, "ui-test CREATE FAILED virsh define") {
		t.Fatalf("log %q", log)
	}

	root, calls = stubRoot(t)
	t.Setenv("STUB_FAIL", "zfs:create")
	res, _ = runCreate(t, root, spec)
	c := calls()
	if res.Exit != 1 || strings.Contains(c, "virsh define") || strings.Contains(c, "zfs destroy") {
		t.Fatalf("first create failing: exit %d calls %s", res.Exit, c)
	}

	// an undo step failing is reported once, not twice
	root, _ = stubRoot(t)
	t.Setenv("STUB_FAIL", "virsh:define zfs:destroy")
	res, _ = runCreate(t, root, spec)
	if got := strings.TrimSpace(string(res.Stderr)); got != "FAILED: virsh define: stub: virsh define failed; undone: zfs destroy -r nvme/vms/ui-test FAILED" {
		t.Fatalf("stderr %q", got)
	}
}

const copyXML = "<domain type='kvm'>\n  <name>puck-next</name>\n</domain>\n"

func copyArgs(file bool) tower.CopyArgs {
	a := tower.CopyArgs{Src: "puck", Name: "puck-next", SrcDataset: "nvme/vms/puck/disk0", Snap: "ui-20261018-1200",
		SrcUUID: "81efe34f-ffc2-47b3-acab-d6e3a5ab0430", UUID: "11111111-2222-4333-8444-555555555555", XML: copyXML}
	if file {
		a.Src, a.SrcDataset, a.FileDisk = "puck.v2", "nvme/vms/puck.v2", true
	}
	return a
}

func runCopy(t *testing.T, root string, a tower.CopyArgs) (runner.Result, error) {
	t.Helper()
	if !a.FileDisk {
		mustWrite(t, filepath.Join(root, "dev/zvol/nvme/vms", a.Name, "disk0"), "")
	}
	return runner.Local{}.Run(context.Background(), tower.ArgvCopyVM(a), []byte(a.XML))
}

func TestArgvCopyVMShape(t *testing.T) {
	argv := tower.ArgvCopyVM(copyArgs(false))
	if argv[0] != "sh" || argv[3] != "towerui-copy" || !slices.Equal(argv[4:], []string{"puck", "puck-next", "nvme/vms/puck/disk0", "zvol", "ui-20261018-1200",
		"81efe34f-ffc2-47b3-acab-d6e3a5ab0430", "11111111-2222-4333-8444-555555555555"}) {
		t.Fatalf("argv %q", argv)
	}
	if tower.ArgvCopyVM(copyArgs(true))[7] != "file" {
		t.Fatal("file flag")
	}
}

func TestCopyScriptZvol(t *testing.T) {
	root, calls := stubRoot(t)
	a := copyArgs(false)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck_VARS.fd"), "PUCK-VARS")
	mustWrite(t, filepath.Join(root, "var/lib/libvirt/swtpm", a.SrcUUID, "tpm2/tpm2-00.permall"), "TPM")
	t.Setenv("STUB_DOMAINS", "puck")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck/disk0")
	res, err := runCopy(t, root, a)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s\n%s", res.Exit, err, res.Stderr, calls())
	}
	inOrder(t, calls(),
		"zfs snapshot nvme/vms/puck/disk0@ui-20261018-1200\n",
		"zfs create -o toweros:new=", " nvme/vms/puck-next\n",
		"zfs clone nvme/vms/puck/disk0@ui-20261018-1200 nvme/vms/puck-next/disk0\n",
		"udevadm settle", "virsh define "+root+"/mnt/nvme/vms/puck-next/create.xml\n")
	if nv, mode := readFile(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck-next_VARS.fd")); nv != "PUCK-VARS" || mode != 0o600 {
		t.Fatalf("nvram %q %o", nv, mode)
	}
	if tpm, _ := readFile(t, filepath.Join(root, "var/lib/libvirt/swtpm", a.UUID, "tpm2/tpm2-00.permall")); tpm != "TPM" {
		t.Fatalf("tpm state %q", tpm)
	}
	if x, mode := readFile(t, filepath.Join(root, "mnt/nvme/vms/puck-next/create.xml")); x != copyXML || mode != 0o600 {
		t.Fatalf("create.xml %q %o", x, mode)
	}
	log, _ := readFile(t, filepath.Join(root, "var/log/toweros/vm-zvol.log"))
	if !strings.Contains(log, " puck-next COPIED like=puck snap=ui-20261018-1200") {
		t.Fatalf("log %q", log)
	}
}

func TestCopyScriptFileDisk(t *testing.T) {
	root, calls := stubRoot(t)
	a := copyArgs(true)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck.v2_VARS.fd"), "V2-VARS")
	t.Setenv("STUB_DOMAINS", "puck.v2")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck.v2")
	res, err := runCopy(t, root, a)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	c := calls()
	inOrder(t, c, "zfs snapshot nvme/vms/puck.v2@ui-20261018-1200\n", "zfs clone nvme/vms/puck.v2@ui-20261018-1200 nvme/vms/puck-next\n", "virsh define")
	if strings.Contains(c, "zfs create") || strings.Contains(c, "udevadm") {
		t.Fatalf("file copy made a dataset or waited for a zvol:\n%s", c)
	}
}

func TestCopyScriptNoTPMState(t *testing.T) {
	root, calls := stubRoot(t)
	a := copyArgs(false)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck_VARS.fd"), "PUCK-VARS")
	t.Setenv("STUB_DOMAINS", "puck")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck/disk0")
	if res, _ := runCopy(t, root, a); res.Exit != 0 || !strings.Contains(calls(), "virsh define") {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/libvirt/swtpm", a.UUID)); err == nil {
		t.Fatal("a swtpm dir was made from nothing")
	}
}

func TestCopyScriptUndo(t *testing.T) {
	root, calls := stubRoot(t)
	a := copyArgs(false)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck_VARS.fd"), "PUCK-VARS")
	mustWrite(t, filepath.Join(root, "var/lib/libvirt/swtpm", a.SrcUUID, "tpm2/x"), "TPM")
	t.Setenv("STUB_DOMAINS", "puck")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck/disk0")
	t.Setenv("STUB_FAIL", "virsh:define")
	res, _ := runCopy(t, root, a)
	if res.Exit != 1 || !strings.HasPrefix(string(res.Stderr), "FAILED: virsh define") {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "virsh define", "zfs destroy -r nvme/vms/puck-next\n", "zfs destroy nvme/vms/puck/disk0@ui-20261018-1200\n")
	if strings.Contains(calls(), "undefine") || !strings.HasSuffix(strings.TrimSpace(string(res.Stderr)), "undone: nothing defined, nvme/vms/puck-next and nvme/vms/puck/disk0@ui-20261018-1200 destroyed") {
		t.Fatalf("calls %s stderr %q", calls(), res.Stderr)
	}
	for _, left := range []string{"etc/libvirt/qemu/nvram/puck-next_VARS.fd", filepath.Join("var/lib/libvirt/swtpm", a.UUID)} {
		if _, err := os.Stat(filepath.Join(root, left)); err == nil {
			t.Fatalf("%s left behind", left)
		}
	}
}

// A clone that fails makes nothing, so the undo has nothing to destroy, does not wait on it and does not
// report a destroy that failed; one that was made is destroyed.
func TestCopyScriptUndoOfAFailedClone(t *testing.T) {
	root, calls := stubRoot(t)
	a := copyArgs(true)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck.v2_VARS.fd"), "V2-VARS")
	t.Setenv("STUB_DOMAINS", "puck.v2")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck.v2")
	t.Setenv("STUB_FAIL", "zfs:clone zfs:destroy:nvme/vms/puck-next")
	res, _ := runCopy(t, root, a)
	if want := "FAILED: zfs clone; undone: nothing defined, nvme/vms/puck.v2@ui-20261018-1200 destroyed"; res.Exit != 1 || !strings.HasSuffix(strings.TrimSpace(string(res.Stderr)), want) {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if n := strings.Count(calls(), "zfs destroy -r "); n != 0 {
		t.Fatalf("%d attempts at a clone that was not made:\n%s", n, calls())
	}

	root, _ = stubRoot(t)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck.v2_VARS.fd"), "V2-VARS")
	t.Setenv("STUB_DOMAINS", "puck.v2")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck.v2")
	t.Setenv("STUB_FAIL", "virsh:define zfs:destroy:nvme/vms/puck-next")
	if res, _ := runCopy(t, root, a); !strings.Contains(string(res.Stderr), "undone: zfs destroy -r nvme/vms/puck-next FAILED") {
		t.Fatalf("the clone was made: stderr %q", res.Stderr)
	}
}

// A dataset someone else makes at the copy's name once the script has looked, which stops the clone, is
// not the copy's to undo: it stays, and its files with it.
func TestCopyScriptUndoSparesADatasetMadeMeanwhile(t *testing.T) {
	const dir = "mnt/nvme/vms/puck-next"
	root, calls := stubRoot(t)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck.v2_VARS.fd"), "V2-VARS")
	t.Setenv("STUB_DOMAINS", "puck.v2")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck.v2")
	t.Setenv("STUB_FAIL", "zfs:clone")
	t.Setenv("STUB_HOOK", "zfs:snapshot")
	t.Setenv("STUB_HOOK_CMD", `echo nvme/vms/puck-next >> "$STUB_LOG.made"; mkdir -p '`+filepath.Join(root, dir)+`' && echo mine > '`+filepath.Join(root, dir, "file")+`'`)
	res, _ := runCopy(t, root, copyArgs(true))
	if want := "FAILED: zfs clone; undone: nothing defined, nvme/vms/puck.v2@ui-20261018-1200 destroyed"; res.Exit != 1 || !strings.HasSuffix(strings.TrimSpace(string(res.Stderr)), want) {
		t.Errorf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	if strings.Contains(calls(), "zfs destroy -r") {
		t.Errorf("calls:\n%s", calls())
	}
	still(t, root, dir+"/file")
}

// A clone made just as the script is interrupted is its own, known by the snapshot it was made from,
// and is undone.
func TestCopyScriptInterruptedAtTheClone(t *testing.T) {
	root, calls := stubRoot(t)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck.v2_VARS.fd"), "V2-VARS")
	t.Setenv("STUB_DOMAINS", "puck.v2")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck.v2")
	t.Setenv("STUB_ORIGIN", "nvme/vms/puck.v2@ui-20261018-1200")
	t.Setenv("STUB_HOOK", "zfs:clone")
	t.Setenv("STUB_HOOK_CMD", `kill -TERM "$(cut -d' ' -f4 "/proc/$PPID/stat")"`)
	res, _ := runCopy(t, root, copyArgs(true))
	if want := "FAILED: interrupted; undone: nothing defined, nvme/vms/puck-next and nvme/vms/puck.v2@ui-20261018-1200 destroyed"; res.Exit != 1 || strings.TrimSpace(string(res.Stderr)) != want {
		t.Errorf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "zfs clone", "zfs destroy -r nvme/vms/puck-next\n", "zfs destroy nvme/vms/puck.v2@ui-20261018-1200\n")
}

// Everything that makes a VM's dataset (New VM, Copy, Restore disk) has it mounted at the VM's folder,
// over whatever is there; the VM's delete would then destroy the dataset and remove what shows. So a
// folder that holds anything is refused before anything is made, and an empty one is taken.
func TestAVMsFolderMustBeFree(t *testing.T) {
	const name, dir, elsewhere = "gw", "mnt/nvme/vms/gw", "mnt/nvme/elsewhere"
	link := func(to string) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			mustWrite(t, filepath.Join(root, elsewhere, "disk.img"), "precious")
			if err := os.Symlink(filepath.Join(root, to), filepath.Join(root, dir)); err != nil {
				t.Fatal(err)
			}
		}
	}
	const holds = "/" + dir + " exists and is not an empty folder: the new dataset would mount over it and hide what it holds; move that away or choose another name"
	for script, run := range map[string]func(*testing.T, string) runner.Result{
		"New VM": func(t *testing.T, root string) runner.Result {
			res, _ := runCreate(t, root, tower.CreateSpec{Name: name, Bytes: 1 << 30, XML: strings.ReplaceAll(blankXML, "ui-test", name)})
			return res
		},
		"Copy, a zvol": func(t *testing.T, root string) runner.Result {
			a := copyArgs(false)
			a.Name = name
			res, _ := runCopy(t, root, a)
			return res
		},
		"Copy, a file": func(t *testing.T, root string) runner.Result {
			a := copyArgs(true)
			a.Name = name
			res, _ := runCopy(t, root, a)
			return res
		},
		"Restore disk": func(t *testing.T, _ string) runner.Result { return runDiskRestore(t, name) },
	} {
		for what, c := range map[string]struct {
			set               func(*testing.T, string)
			mounted, canmount string
			want              string
		}{
			"a file in it":       {func(t *testing.T, root string) { mustWrite(t, filepath.Join(root, dir, "disk.img"), "precious") }, "", "", holds},
			"a hidden file":      {func(t *testing.T, root string) { mustWrite(t, filepath.Join(root, dir, ".x"), "precious") }, "", "", holds},
			"a file at its path": {func(t *testing.T, root string) { mustWrite(t, filepath.Join(root, dir), "precious") }, "", "", holds},
			"a link":             {link(elsewhere), "", "", holds},
			"a dangling link":    {link("nowhere"), "", "", holds},
			"another dataset mounted there, empty": {func(t *testing.T, root string) {
				addMount(t, root, "nvme/films", "/", dir)
				if err := os.Remove(filepath.Join(root, dir, "film.mkv")); err != nil {
					t.Fatal(err)
				}
			}, "", "", "nvme/films is mounted at /" + dir + ": unmount it, or give it another mountpoint, first"},
			"nvme/vms not mounted":    {nil, "no", "on", "nvme/vms is not mounted, and the new dataset could hide files it holds at /" + dir + ": run zfs set canmount=off nvme/vms first, as towerOS makes it (mounted, it would hide the VMs' folders)"},
			"nvme/vms never mounted":  {nil, "no", "off", ""},
			"no folder":               {nil, "", "", ""},
			"an empty folder":         {func(t *testing.T, root string) { mkdir(t, filepath.Join(root, dir)) }, "", "", ""},
			"another VM's, name more": {func(t *testing.T, root string) { mustWrite(t, filepath.Join(root, dir+".v2", "disk.img"), "precious") }, "", "", ""},
		} {
			t.Run(script+", "+what, func(t *testing.T) {
				root, calls := stubRoot(t)
				mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck_VARS.fd"), "V")
				mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck.v2_VARS.fd"), "V")
				mkdir(t, filepath.Join(root, "mnt/nvme/vms"))
				t.Setenv("STUB_DOMAINS", "puck|puck.v2")
				t.Setenv("STUB_DATASETS", "nvme/vms|nvme/vms/puck/disk0|nvme/vms/puck.v2|"+replica+"@"+bk)
				t.Setenv("STUB_MOUNTED", c.mounted)
				t.Setenv("STUB_CANMOUNT", c.canmount)
				if c.set != nil {
					c.set(t, root)
				}
				mustWrite(t, filepath.Join(root, "dev/zvol/nvme/vms", name, "disk0"), "")
				res := run(t, root)
				got := strings.TrimSpace(strings.ReplaceAll(string(res.Stderr), root, ""))
				if c.want == "" {
					if res.Exit != 0 {
						t.Fatalf("exit %d stderr %q", res.Exit, got)
					}
					return
				}
				if res.Exit != 2 || got != "REFUSED: "+c.want {
					t.Errorf("exit %d stderr %q, want %q", res.Exit, got, c.want)
				}
				if made := calls(); strings.Contains(made, "zfs create") || strings.Contains(made, "zfs clone") || strings.Contains(made, "zfs snapshot") {
					t.Errorf("a refusal made something:\n%s", made)
				}
			})
		}
	}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestCopyScriptRefuses(t *testing.T) {
	root, calls := stubRoot(t)
	t.Setenv("STUB_DOMAINS", "puck|puck-next")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck/disk0")
	res, _ := runCopy(t, root, copyArgs(false))
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: a domain 'puck-next' exists") || strings.Contains(calls(), "zfs snapshot") {
		t.Fatalf("exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
	t.Setenv("STUB_DOMAINS", "puck")
	t.Setenv("STUB_DATASETS", "")
	if res, _ = runCopy(t, root, copyArgs(false)); res.Exit != 2 || !strings.Contains(string(res.Stderr), "no dataset nvme/vms/puck/disk0") {
		t.Fatalf("missing source dataset: exit %d stderr %s", res.Exit, res.Stderr)
	}
}

func TestDefineScript(t *testing.T) {
	root, calls := stubRoot(t)
	old := "<domain><name>puck</name><old/></domain>"
	t.Setenv("STUB_XML", old)
	t.Setenv("STUB_DOMAINS", "puck")
	argv := tower.ArgvDefineVM("puck", "20261018-1200")
	if argv[3] != "towerui-define" || !slices.Equal(argv[4:], []string{"puck", "20261018-1200"}) {
		t.Fatalf("argv %q", argv)
	}
	res, err := runner.Local{}.Run(context.Background(), argv, []byte(copyXML))
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	backup := filepath.Join(root, "mnt/nvme/vms/puck/towerui-20261018-1200.xml")
	if strings.TrimSpace(string(res.Stdout)) != "/mnt/nvme/vms/puck/towerui-20261018-1200.xml" {
		t.Fatalf("stdout %q", res.Stdout)
	}
	inOrder(t, calls(), "virsh dumpxml --inactive --security-info puck\n", "virsh define "+root+"/mnt/nvme/vms/puck/towerui-20261018-1200-new.xml\n")
	if b, mode := readFile(t, backup); b != old+"\n" || mode != 0o600 {
		t.Fatalf("backup %q %o", b, mode)
	}
	if n, _ := readFile(t, backup[:len(backup)-4]+"-new.xml"); n != copyXML {
		t.Fatalf("new %q", n)
	}
}

// The editor's restore of a definition libvirt accepted but towerui refused on read-back defines
// the define's kept copy again and logs it in vm-zvol.log with why, as a define logs; a restore
// that fails is logged too. The reason stays on its one line.
func TestRestoreScript(t *testing.T) {
	root, calls := stubRoot(t)
	t.Setenv("STUB_DOMAINS", "puck")
	argv := tower.ArgvRestoreVM("puck", "20261018-1200", "a refused\nread-back")
	if argv[0] != "sh" || argv[1] != "-c" || argv[3] != "towerui-restore" || !slices.Equal(argv[4:], []string{"puck", "20261018-1200", "a refused read-back"}) {
		t.Fatalf("argv %q", argv)
	}
	mustWrite(t, filepath.Join(root, "mnt/nvme/vms/puck/towerui-20261018-1200.xml"), "<domain><name>puck</name><old/></domain>")
	res, err := runner.Local{}.Run(context.Background(), argv, nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	if c := calls(); c != "virsh define "+root+"/mnt/nvme/vms/puck/towerui-20261018-1200.xml\n" {
		t.Fatalf("calls %q", c)
	}
	logf := filepath.Join(root, "var/log/toweros/vm-zvol.log")
	log, _ := readFile(t, logf)
	if !strings.HasSuffix(log, " puck RESTORED backup=/mnt/nvme/vms/puck/towerui-20261018-1200.xml after a refused read-back\n") || strings.Count(log, "\n") != 1 {
		t.Fatalf("vm-zvol.log %q", log)
	}

	t.Setenv("STUB_FAIL", "virsh:define")
	res, _ = runner.Local{}.Run(context.Background(), tower.ArgvRestoreVM("puck", "20261018-1200", "an unparseable read-back"), nil)
	if res.Exit != 1 || strings.TrimSpace(string(res.Stderr)) != "FAILED: virsh define: stub: virsh define failed" {
		t.Fatalf("failed restore: exit %d stderr %q", res.Exit, res.Stderr)
	}
	log, _ = readFile(t, logf)
	if !strings.HasSuffix(log, " puck RESTORE FAILED backup=/mnt/nvme/vms/puck/towerui-20261018-1200.xml after an unparseable read-back\n") || strings.Count(log, "\n") != 2 {
		t.Fatalf("vm-zvol.log %q", log)
	}
}

// RestoreVM runs the restore under Tower's lock.
func TestRestoreVMRunsUnderTowersLock(t *testing.T) {
	f := &runnertest.Fake{}
	argv := tower.Locked(tower.ArgvRestoreVM("puck", "s", "a failed read-back"))
	f.Set(runner.Result{}, argv...)
	if err := tower.RestoreVM(context.Background(), f, "puck", "s", "a failed read-back"); err != nil || len(f.Calls()) != 1 {
		t.Fatalf("%v %q", err, f.Calls())
	}
	f.Set(runner.Result{Exit: 1, Stderr: []byte("FAILED: virsh define: e\n")}, argv...)
	if err := tower.RestoreVM(context.Background(), f, "puck", "s", "a failed read-back"); err == nil || !strings.Contains(err.Error(), "FAILED: virsh define: e") {
		t.Fatalf("failure: %v", err)
	}
}

func TestDefineScriptRestores(t *testing.T) {
	root, calls := stubRoot(t)
	t.Setenv("STUB_XML", "<old/>")
	t.Setenv("STUB_DOMAINS", "puck")
	t.Setenv("STUB_FAIL_ONCE", "virsh:define")
	res, _ := runner.Local{}.Run(context.Background(), tower.ArgvDefineVM("puck", "s"), []byte(copyXML))
	if res.Exit != 1 || !strings.HasPrefix(string(res.Stderr), "FAILED: virsh define: stub: virsh define failed once; restored") {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "virsh define "+root+"/mnt/nvme/vms/puck/towerui-s-new.xml\n", "virsh define "+root+"/mnt/nvme/vms/puck/towerui-s.xml\n")
}

func TestDefineScriptRefusesUnknownVM(t *testing.T) {
	_, calls := stubRoot(t)
	res, _ := runner.Local{}.Run(context.Background(), tower.ArgvDefineVM("nope", "s"), []byte(copyXML))
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: no domain 'nope'") || strings.Contains(calls(), "define") {
		t.Fatalf("exit %d stderr %s calls %s", res.Exit, res.Stderr, calls())
	}
}

func TestParseSnapTxg(t *testing.T) {
	got, err := tower.ParseSnapTxg([]byte("nvme/vms/new@p0\t10\nnvme/vms/new@ui-1\t100\n"))
	if err != nil || !slices.Equal(got, []tower.SnapTxg{{Name: "p0", Txg: 10}, {Name: "ui-1", Txg: 100}}) {
		t.Fatalf("%v %+v", err, got)
	}
	if _, err := tower.ParseSnapTxg([]byte("nvme/vms/new@p0\tx\n")); err == nil {
		t.Fatal("bad txg accepted")
	}
	if argv := tower.ArgvListSnapTxg("nvme/vms/new"); !slices.Equal(argv, []string{"zfs", "list", "-Hp", "-t", "snapshot", "-d", "1", "-o", "name,createtxg", "nvme/vms/new"}) {
		t.Fatalf("argv %q", argv)
	}
}

func TestDeleteArgvs(t *testing.T) {
	if argv := tower.ArgvPromote("nvme/vms/new/disk0", "Desktop 11", oldUUID); !slices.Equal(argv[3:], []string{"towerui-promote", "nvme/vms/new/disk0", "Desktop 11",
		tower.VMDataset("Desktop 11"), tower.VMDir("Desktop 11"), "/var/lib/libvirt/swtpm/" + oldUUID}) {
		t.Errorf("promote %q", argv)
	}
	// the layout comes from names.go, the TPM state's directory from a UUID in libvirt's form only
	argv := tower.ArgvDeleteTail("Desktop 11", oldUUID, false)
	if argv[0] != "sh" || argv[1] != "-c" || argv[3] != "towerui-delete" || !slices.Equal(argv[4:], []string{"Desktop 11", tower.VMDataset("Desktop 11"),
		tower.VMDir("Desktop 11"), tower.NVRAMPath("Desktop 11"), "/var/lib/libvirt/swtpm/" + oldUUID}) {
		t.Fatalf("tail %q", argv)
	}
	for _, uuid := range []string{"", "../../..", "81EFE34F-FFC2-47B3-ACAB-D6E3A5AB0430", oldUUID + "/x"} {
		if tpm := tower.ArgvDeleteTail("old", uuid, false)[8]; tpm != "" {
			t.Errorf("uuid %q: TPM state %q", uuid, tpm)
		}
	}
	if nv := tower.ArgvDeleteTail("old", oldUUID, true)[7]; nv != "-" {
		t.Errorf("a kept NVRAM file is passed as %q", nv)
	}
	if !tower.UUIDRe.MatchString(oldUUID) || tower.UUIDRe.MatchString("81EFE34F-FFC2-47B3-ACAB-D6E3A5AB0430") || !tower.UUIDRe.MatchString(tower.NewUUID()) {
		t.Error("UUIDRe is not libvirt's form")
	}
}

// oldUUID is the deleted VM's in the delete tests.
const oldUUID = "11111111-2222-4333-8444-555555555555"

// deleteTailRoot is a fake Tower holding the shut-off VM old: its domain, its dataset, its NVRAM
// file, its TPM state and its directory, none of which the stub virsh or zfs removes.
func deleteTailRoot(t *testing.T) (root string, calls func() string) {
	t.Helper()
	root, calls = stubRoot(t)
	t.Setenv("STUB_DOMAINS", "old")
	t.Setenv("STUB_DATASETS", "nvme/vms/old")
	t.Setenv("STUB_DOMSTATE", "")
	t.Setenv("STUB_DESTROY_RM", "")
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/old_VARS.fd"), "VARS")
	mustWrite(t, filepath.Join(root, "var/lib/libvirt/swtpm", oldUUID, "tpm2/tpm2-00.permall"), "TPM")
	mustWrite(t, filepath.Join(root, "mnt/nvme/vms/old/create.xml"), "<domain/>")
	return root, calls
}

// stubRm puts the stub first on PATH as rm too: it runs the real rm unless STUB_FAIL names the call.
func stubRm(t *testing.T) {
	t.Helper()
	stub, err := filepath.Abs("testdata/stubs/stub.sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(stub, filepath.Join(bin, "rm")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

func runDeleteTail(t *testing.T) runner.Result {
	t.Helper()
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvDeleteTail("old", oldUUID, false), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func vmLog(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "var/log/toweros/vm-zvol.log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func gone(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", p, err)
		}
	}
}

func still(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(filepath.Join(root, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

var (
	oldNV  = "etc/libvirt/qemu/nvram/old_VARS.fd"
	oldTPM = "var/lib/libvirt/swtpm/" + oldUUID
	oldDir = "mnt/nvme/vms/old"
)

// The tail checks on Tower that the VM is shut off, undefines it, removes what libvirt left of its
// NVRAM and TPM state, destroys its dataset and removes its directory, printing each step as it
// starts, and logs the delete in vm-zvol.log.
func TestDeleteTailScript(t *testing.T) {
	root, calls := deleteTailRoot(t)
	res := runDeleteTail(t)
	if res.Exit != 0 {
		t.Fatalf("exit %d stderr %s\n%s", res.Exit, res.Stderr, calls())
	}
	inOrder(t, calls(), "virsh domstate old\n", "virsh undefine --nvram --tpm old\n", "zfs destroy -r nvme/vms/old\n")
	if want := "virsh undefine old\nrm -f /" + oldNV + "\nrm -rf /" + oldTPM + "\nzfs destroy -r nvme/vms/old\nrmdir /" + oldDir + "\n"; string(res.Stdout) != want {
		t.Fatalf("steps %q, want %q", res.Stdout, want)
	}
	gone(t, root, oldNV, oldTPM, oldDir)
	if log := vmLog(t, root); !strings.HasSuffix(log, " old DELETED\n") || strings.Count(log, "\n") != 1 {
		t.Fatalf("vm-zvol.log %q", log)
	}
}

// What libvirt and zfs removed themselves (the NVRAM file and TPM state with the undefine, the
// mount point with the destroy) is not a step.
func TestDeleteTailOnlyRemovesLeftovers(t *testing.T) {
	root, _ := deleteTailRoot(t)
	t.Setenv("STUB_HOOK", "virsh:undefine")
	t.Setenv("STUB_HOOK_CMD", "rm -rf '"+filepath.Join(root, oldNV)+"' '"+filepath.Join(root, oldTPM)+"'")
	t.Setenv("STUB_DESTROY_RM", filepath.Join(root, oldDir))
	res := runDeleteTail(t)
	if res.Exit != 0 || string(res.Stdout) != "virsh undefine old\nzfs destroy -r nvme/vms/old\n" {
		t.Fatalf("exit %d stdout %q stderr %s", res.Exit, res.Stdout, res.Stderr)
	}
}

// An NVRAM file the tail is told to keep ("-": another domain names it) stays, whoever else's it is.
func TestDeleteTailKeepsASharedNVRAM(t *testing.T) {
	root, calls := deleteTailRoot(t)
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvDeleteTail("old", oldUUID, true), nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s\n%s", res.Exit, err, res.Stderr, calls())
	}
	if strings.Contains(string(res.Stdout), "rm -f") {
		t.Fatalf("steps %q", res.Stdout)
	}
	still(t, root, oldNV)
	gone(t, root, oldTPM, oldDir)
}

// A create towerui cannot read back is undone as the create script undoes itself: the VM undefined
// with its NVRAM file but never --tpm (it never ran, and the vTPM state under a kept <uuid> is the
// operator's), then its new tree destroyed.
func TestUndoCreateScript(t *testing.T) {
	root, calls := deleteTailRoot(t)
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvUndoCreate("old", false), nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s\n%s", res.Exit, err, res.Stderr, calls())
	}
	c := calls()
	inOrder(t, c, "virsh domstate old\n", "virsh undefine --nvram old\n", "zfs destroy -r nvme/vms/old\n")
	if strings.Contains(c, "--tpm") {
		t.Fatalf("calls:\n%s", c)
	}
	gone(t, root, oldNV, oldDir)
	still(t, root, oldTPM)
	if log := vmLog(t, root); !strings.HasSuffix(log, " old CREATE UNDONE (nvme/vms/old destroyed)\n") {
		t.Fatalf("vm-zvol.log %q", log)
	}
}

// On an existing disk (Restore's) the undo keeps the disk and its dataset: only the VM, its NVRAM
// file and the create.xml written beside the disk go.
func TestUndoCreateKeepsAnExistingDisk(t *testing.T) {
	root, calls := deleteTailRoot(t)
	t.Setenv("STUB_DATASETS", "nvme/vms/old|nvme/vms/old/disk0")
	mustWrite(t, filepath.Join(root, oldDir, "notes"), "x")
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvUndoCreate("old", true), nil)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d err %v stderr %s\n%s", res.Exit, err, res.Stderr, calls())
	}
	if c := calls(); strings.Contains(c, "destroy") || strings.Contains(c, "--tpm") || !strings.Contains(c, "virsh undefine --nvram old\n") {
		t.Fatalf("calls:\n%s", c)
	}
	gone(t, root, oldNV, oldDir+"/create.xml")
	still(t, root, oldTPM, oldDir+"/notes")
	if log := vmLog(t, root); !strings.HasSuffix(log, " old CREATE UNDONE (nvme/vms/old/disk0 kept)\n") {
		t.Fatalf("vm-zvol.log %q", log)
	}
}

// A VM started since it was made is not undone, and nothing is removed.
func TestUndoCreateRefusesAVMNotShutOff(t *testing.T) {
	root, calls := deleteTailRoot(t)
	t.Setenv("STUB_DOMSTATE", "running")
	res, _ := runner.Local{}.Run(context.Background(), tower.ArgvUndoCreate("old", false), nil)
	if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: old is not shut off (running)") || strings.Contains(calls(), "undefine") {
		t.Fatalf("exit %d stderr %s\n%s", res.Exit, res.Stderr, calls())
	}
	still(t, root, oldNV, oldDir)
}

// A VM started since the policy's check (by hand, or by another towerui instance) is refused before
// anything is undefined or destroyed, as is one whose state cannot be read.
func TestDeleteTailRefusesAVMNotShutOff(t *testing.T) {
	root, calls := deleteTailRoot(t)
	for _, state := range []string{"running", "paused", "in shutdown", "crashed"} {
		t.Setenv("STUB_DOMSTATE", state)
		res := runDeleteTail(t)
		if res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: old is not shut off") {
			t.Fatalf("%q: exit %d stderr %s", state, res.Exit, res.Stderr)
		}
	}
	t.Setenv("STUB_DOMSTATE", "")
	t.Setenv("STUB_FAIL", "virsh:domstate")
	if res := runDeleteTail(t); res.Exit != 2 || !strings.Contains(string(res.Stderr), "REFUSED: old is not shut off") {
		t.Fatalf("domstate failed: exit %d stderr %s", res.Exit, res.Stderr)
	}
	if c := calls(); strings.Contains(c, "undefine") || strings.Contains(c, "zfs") {
		t.Fatalf("calls %s", c)
	}
	still(t, root, oldNV, oldTPM, oldDir)
	if log := vmLog(t, root); log != "" {
		t.Fatalf("a refusal was logged as a delete: %q", log)
	}
}

// Each step's failure stops the tail there: the step is named on stderr with its command's own
// words and in vm-zvol.log, the steps before it are done and the ones after it are not run.
func TestDeleteTailStopsAtEachStep(t *testing.T) {
	for _, c := range []struct {
		fail string // STUB_FAIL, with ROOT for the fake Tower's root
		step string
		why  string
		done []string // what is gone
		left []string // what is still there
		ran  string   // the last command that ran
		not  string   // a command that must not run, if any
	}{
		{"virsh:undefine", "virsh undefine old", "stub: virsh undefine failed", nil, []string{oldNV, oldTPM, oldDir}, "virsh undefine", "zfs destroy"},
		{"rm:-f:ROOT/" + oldNV, "rm -f /" + oldNV, "stub: rm -f failed", nil, []string{oldNV, oldTPM, oldDir}, "rm -f", "zfs destroy"},
		{"rm:-rf:ROOT/" + oldTPM, "rm -rf /" + oldTPM, "stub: rm -rf failed", []string{oldNV}, []string{oldTPM, oldDir}, "rm -rf --one-file-system --preserve-root=all ROOT/" + oldTPM, "zfs destroy"},
		{"zfs:destroy", "zfs destroy -r nvme/vms/old", "stub: zfs destroy failed", []string{oldNV, oldTPM}, []string{oldDir}, "zfs destroy", "rm -f ROOT/" + oldDir},
		{"rm:-f:ROOT/" + oldDir + "/towerui-[0-9]*.xml", "rmdir /" + oldDir, "stub: rm -f failed", []string{oldNV, oldTPM}, []string{oldDir}, "rm -f ROOT/" + oldDir, ""},
	} {
		t.Run(c.step, func(t *testing.T) {
			root, calls := deleteTailRoot(t)
			stubRm(t)
			t.Setenv("STUB_FAIL", strings.ReplaceAll(c.fail, "ROOT", root))
			res := runDeleteTail(t)
			if want := "FAILED at " + c.step + ": " + c.why; res.Exit != 1 || strings.TrimSpace(string(res.Stderr)) != want {
				t.Fatalf("exit %d stderr %q, want %q", res.Exit, res.Stderr, want)
			}
			if steps := lines(res.Stdout); len(steps) == 0 || steps[len(steps)-1] != c.step {
				t.Fatalf("steps %q end before %q", steps, c.step)
			}
			cl := calls()
			if !strings.Contains(cl, strings.ReplaceAll(c.ran, "ROOT", root)) || c.not != "" && strings.Contains(cl, strings.ReplaceAll(c.not, "ROOT", root)) {
				t.Fatalf("calls:\n%s", cl)
			}
			gone(t, root, c.done...)
			still(t, root, c.left...)
			if log := vmLog(t, root); !strings.HasSuffix(log, " old DELETE FAILED at "+c.step+"\n") || strings.Count(log, "\n") != 1 {
				t.Fatalf("vm-zvol.log %q", log)
			}
		})
	}
}

// The dataset's destroy is retried while the zvol is still busy (the prelude's destroy_ds), ten
// times; a last attempt after those says why it still fails.
func TestDeleteTailRetriesTheDestroy(t *testing.T) {
	root, calls := deleteTailRoot(t)
	t.Setenv("STUB_FAIL_ONCE", "zfs:destroy")
	if res := runDeleteTail(t); res.Exit != 0 {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if n := strings.Count(calls(), "zfs destroy -r nvme/vms/old\n"); n != 2 {
		t.Fatalf("%d attempts:\n%s", n, calls())
	}
	gone(t, root, oldDir)

	_, calls = deleteTailRoot(t)
	t.Setenv("STUB_FAIL_ONCE", "")
	t.Setenv("STUB_FAIL", "zfs:destroy")
	if res := runDeleteTail(t); res.Exit != 1 {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if n := strings.Count(calls(), "zfs destroy -r nvme/vms/old\n"); n != 11 {
		t.Fatalf("%d attempts, want 10 and the one that says why:\n%s", n, calls())
	}
}

// A VM with no dataset of its own (one with no disk, made elsewhere) has none to destroy, which zfs
// says at once: the delete goes on to the end. A list that fails without saying so proves nothing:
// the delete refuses, and an undo's destroy has failed.
func TestDeleteTailWithoutADataset(t *testing.T) {
	root, calls := deleteTailRoot(t)
	t.Setenv("STUB_DATASETS", "nvme/vms/other")
	t.Setenv("STUB_FAIL", "zfs:destroy")
	res := runDeleteTail(t)
	if res.Exit != 0 {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	if n := strings.Count(calls(), "zfs destroy "); n != 1 {
		t.Fatalf("%d attempts at a dataset that is not there:\n%s", n, calls())
	}
	gone(t, root, oldNV, oldTPM, oldDir)
	if log := vmLog(t, root); !strings.HasSuffix(log, " old DELETED\n") {
		t.Fatalf("vm-zvol.log %q", log)
	}

	root, _ = deleteTailRoot(t)
	t.Setenv("STUB_DATASETS", "nvme/vms/other")
	t.Setenv("STUB_FAIL", "zfs:destroy zfs:list")
	if res := runDeleteTail(t); res.Exit != 2 || string(res.Stderr) != "REFUSED: could not list the disks in nvme/vms/old\n" {
		t.Fatalf("the list failed too: exit %d stderr %s", res.Exit, res.Stderr)
	}
	still(t, root, oldNV, oldTPM, oldDir)
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvUndoCreate("old", false), nil)
	if err != nil || res.Exit != 1 || !strings.Contains(string(res.Stderr), "zfs destroy -r nvme/vms/old") {
		t.Fatalf("the undo: exit %d err %v stderr %s", res.Exit, err, res.Stderr)
	}
	still(t, root, oldDir)
}

// Whatever is mounted at the VM's directory or in it, but for the VM's own datasets, is not the VM's:
// the delete refuses before it undefines anything, dataset of its own or not, and says what it is.
func TestDeleteTailRefusesAForeignMount(t *testing.T) {
	for name, c := range map[string]struct {
		vm, source, dir, at string
		want                string
	}{
		"a dataset below":              {"old", "nvme/films", "/", oldDir + "/films", "nvme/films is mounted at /" + oldDir + "/films"},
		"a dataset deep below":         {"old", "hdd/tank", "/", oldDir + "/a/b/c", "hdd/tank is mounted at /" + oldDir + "/a/b/c"},
		"a dataset on it":              {"old", "nvme/films", "/", oldDir, "nvme/films is mounted at /" + oldDir},
		"a dataset with a space":       {"old", "nvme/my films", "/", oldDir + "/my films", "nvme/my films is mounted at /" + oldDir + "/my films"},
		"below a VM with a space":      {"Desktop 11", "nvme/films", "/", "mnt/nvme/vms/Desktop 11/films", "nvme/films is mounted at /mnt/nvme/vms/Desktop 11/films"},
		"a folder of another dataset":  {"old", "nvme", "/data", oldDir + "/data", "nvme is mounted at /" + oldDir + "/data"},
		"a folder of its own dataset":  {"old", "nvme/vms/old", "/x", oldDir + "/y", "nvme/vms/old is mounted at /" + oldDir + "/y"},
		"a VM's whose name starts so":  {"old", "nvme/vms/old.v2", "/", oldDir + "/v2", "nvme/vms/old.v2 is mounted at /" + oldDir + "/v2"},
		"a dataset on its TPM's state": {"old", "nvme/films", "/", oldTPM, "nvme/films is mounted at /" + oldTPM},
	} {
		for _, datasets := range []string{"nvme/vms", "nvme/vms|nvme/vms/" + c.vm} {
			t.Run(name+", datasets "+datasets, func(t *testing.T) {
				root, calls := deleteTailRoot(t)
				t.Setenv("STUB_DOMAINS", c.vm)
				t.Setenv("STUB_DATASETS", datasets)
				if datasets == "nvme/vms" {
					t.Setenv("STUB_FAIL", "zfs:destroy")
				}
				addMount(t, root, c.source, c.dir, c.at)
				res, err := runner.Local{}.Run(context.Background(), tower.ArgvDeleteTail(c.vm, oldUUID, false), nil)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.ReplaceAll(string(res.Stderr), root, ""); res.Exit != 2 || !strings.HasPrefix(got, "REFUSED: "+c.want+":") || len(res.Stdout) != 0 {
					t.Errorf("exit %d stderr %q stdout %q", res.Exit, got, res.Stdout)
				}
				if strings.Contains(calls(), "undefine") || strings.Contains(calls(), "destroy") {
					t.Errorf("calls:\n%s", calls())
				}
				still(t, root, c.at+"/film.mkv")
			})
		}
	}

	root, _ := deleteTailRoot(t)
	if err := os.Remove(filepath.Join(root, "proc/self/mountinfo")); err != nil {
		t.Fatal(err)
	}
	if res := runDeleteTail(t); res.Exit != 2 || !strings.Contains(string(res.Stderr), "cannot read Tower's mounts") {
		t.Errorf("mounts unread: exit %d stderr %q", res.Exit, res.Stderr)
	}
	still(t, root, oldNV, oldTPM, oldDir)
}

// The VM's own mounts, its datasets' and their snapshots', stand in no delete's way: the destroy
// takes them. Nor does what is mounted beside its directory.
// The VM's own dataset may be mounted elsewhere, and zfs does not destroy it while another one is
// mounted in there: the delete is refused before the undefine, at a promote too.
func TestDeleteRefusesAForeignMountInItsOwnDataset(t *testing.T) {
	const own = "mnt/nvme/else where"
	for name, c := range map[string]struct{ ownDS, source, dir, at, want string }{
		"a dataset":                  {"nvme/vms/old", "nvme/films", "/", own + "/films", "nvme/films is mounted at /" + own + "/films"},
		"a dataset over it":          {"nvme/vms/old", "nvme/films", "/", own, "nvme/films is mounted at /" + own},
		"in a dataset below its":     {"nvme/vms/old/data", "nvme/my films", "/", own + "/a/b", "nvme/my films is mounted at /" + own + "/a/b"},
		"a folder bound in it":       {"nvme/vms/old", "nvme", "/data", own + "/data", "nvme is mounted at /" + own + "/data"},
		"its own, below":             {"nvme/vms/old", "nvme/vms/old/data", "/", own + "/data", ""},
		"beside it, the name longer": {"nvme/vms/old", "nvme/films", "/", own + ".v2/films", ""},
		"in another VM's":            {"nvme/vms/old.v2", "nvme/films", "/", own + "/films", ""},
	} {
		t.Run(name, func(t *testing.T) {
			root, calls := deleteTailRoot(t)
			addMount(t, root, c.ownDS, "/", own)
			addMount(t, root, c.source, c.dir, c.at)
			for script, argv := range map[string][]string{"promote": tower.ArgvPromote("nvme/vms/new", "old", oldUUID), "tail": tower.ArgvDeleteTail("old", oldUUID, false)} {
				if script == "tail" && c.want == "" {
					continue
				}
				res, err := runner.Local{}.Run(context.Background(), argv, nil)
				if err != nil {
					t.Fatal(err)
				}
				got := strings.ReplaceAll(string(res.Stderr), root, "")
				if c.want == "" && (res.Exit != 0 || got != "") || c.want != "" && (res.Exit != 2 || !strings.HasPrefix(got, "REFUSED: "+c.want+":")) {
					t.Errorf("%s: exit %d stderr %q", script, res.Exit, got)
				}
			}
			if c.want != "" && (strings.Contains(calls(), "zfs promote") || strings.Contains(calls(), "undefine")) {
				t.Errorf("calls:\n%s", calls())
			}
		})
	}
}

// The folder a VM's dataset was mounted over shows once that is destroyed. What it holds was hidden,
// so it is not the VM's: it stays, and the delete says so. An empty one goes.
func TestDeleteTailKeepsWhatLayUnderTheDataset(t *testing.T) {
	for under, want := range map[string]string{
		"/disk.img": "FAILED at rmdir /" + oldDir + ": the VM and its dataset are gone, but the folder that was mounted over holds files, hidden until now, which are not the VM's: look before you remove them",
		"":          "",
	} {
		root, _ := deleteTailRoot(t)
		dir := filepath.Join(root, oldDir)
		addMount(t, root, "nvme/vms/old", "/", oldDir)
		t.Setenv("STUB_HOOK", "zfs:destroy") // which unmounts it, and removes the folder if it is empty
		t.Setenv("STUB_HOOK_CMD", "sed -i '/vms.old /d' '"+filepath.Join(root, "proc/self/mountinfo")+"'; mv '"+dir+"' '"+root+"/destroyed'; mkdir '"+dir+"'; [ -z '"+under+"' ] || echo precious > '"+dir+under+"'")
		res := runDeleteTail(t)
		if got := strings.TrimSpace(string(res.Stderr)); got != want || (res.Exit == 1) != (want != "") {
			t.Errorf("under %q: exit %d stderr %q", under, res.Exit, got)
		}
		if under == "" {
			gone(t, root, oldDir)
		} else {
			still(t, root, oldDir+under)
		}
	}
}

// A VM's dataset that is not mounted at its folder leaves that a plain one of the pool's: of what it
// holds, only the XML files are towerui's. The rest stays, and the delete says so.
func TestDeleteTailOfAnUnmountedDatasetKeepsOtherFiles(t *testing.T) {
	kept := "FAILED at rmdir /" + oldDir + ": the VM and its dataset are gone, but the folder holds files that are not the VM's, whose dataset was not mounted there: look before you remove them"
	for name, others := range map[string][]string{"none": nil, "files": {"disk.img", "notes.xml", "towerui-notes.xml", ".hidden", "sub/create.xml"}} {
		root, _ := deleteTailRoot(t)
		own := []string{"create.xml", "towerui-20261201-000000.xml", "towerui-20261201-000000-new.xml"}
		for _, f := range append(own, others...) {
			mustWrite(t, filepath.Join(root, oldDir, f), "precious")
		}
		want, exit := "", 0
		if others != nil {
			want, exit = kept, 1
		}
		if res := runDeleteTail(t); res.Exit != exit || strings.TrimSpace(string(res.Stderr)) != want {
			t.Errorf("%s: exit %d stderr %q, want %q", name, res.Exit, res.Stderr, want)
		}
		if others == nil {
			gone(t, root, oldDir)
		}
		for _, f := range own {
			gone(t, root, oldDir+"/"+f)
		}
		for _, f := range others {
			still(t, root, oldDir+"/"+f)
		}
	}
}

func TestDeleteTailWithItsOwnMounts(t *testing.T) {
	root, _ := deleteTailRoot(t)
	for at, source := range map[string]string{oldDir: "nvme/vms/old", oldDir + "/data": "nvme/vms/old/data", oldDir + "/.zfs/snapshot/ui-1": "nvme/vms/old@ui-1",
		"mnt/nvme/vms/old.v2": "nvme/vms/old.v2", "mnt/nvme/films": "nvme/films"} {
		addMount(t, root, source, "/", at)
	}
	t.Setenv("STUB_HOOK", "zfs:destroy") // which unmounts them
	t.Setenv("STUB_HOOK_CMD", "sed -i '/vms.old[ /]/d' '"+filepath.Join(root, "proc/self/mountinfo")+"'")
	t.Setenv("STUB_DESTROY_RM", filepath.Join(root, oldDir))
	if res := runDeleteTail(t); res.Exit != 0 {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	gone(t, root, oldDir)
	still(t, root, "mnt/nvme/vms/old.v2/film.mkv", "mnt/nvme/films/film.mkv")
}

// A dataset mounted there once the VM is undefined stops the removal of the directory: its files stay.
func TestDeleteTailStopsAtAMountMadeMeanwhile(t *testing.T) {
	root, _ := deleteTailRoot(t)
	mustWrite(t, filepath.Join(root, oldDir, "films/film.mkv"), "precious")
	t.Setenv("STUB_HOOK", "zfs:destroy")
	t.Setenv("STUB_HOOK_CMD", "printf '%s' '"+mountLine(t, root, "nvme/films", "/", oldDir+"/films")+"' >> '"+filepath.Join(root, "proc/self/mountinfo")+"'")
	res := runDeleteTail(t)
	if got := strings.ReplaceAll(string(res.Stderr), root, ""); res.Exit != 1 || !strings.HasPrefix(got, "FAILED at rmdir /"+oldDir+": nvme/films is mounted at /"+oldDir+"/films") {
		t.Errorf("exit %d stderr %q", res.Exit, got)
	}
	still(t, root, oldDir+"/films/film.mkv")
}

// A directory that is a link is removed as one: what it leads to stays.
func TestDeleteTailRemovesALinkNotItsTarget(t *testing.T) {
	root, _ := deleteTailRoot(t)
	mustWrite(t, filepath.Join(root, "mnt/hdd/films/film.mkv"), "precious")
	if err := os.RemoveAll(filepath.Join(root, oldDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "mnt/hdd/films"), filepath.Join(root, oldDir)); err != nil {
		t.Fatal(err)
	}
	if res := runDeleteTail(t); res.Exit != 0 {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	gone(t, root, oldDir)
	still(t, root, "mnt/hdd/films/film.mkv")
}

// The undos remove no more than the delete does: with a dataset mounted in the new VM's directory
// meanwhile, its files stay and the report says why the directory does.
func TestUndoStopsAtAForeignMount(t *testing.T) {
	const newDir = "mnt/nvme/vms/puck-next"
	mount := func(t *testing.T, root string) { // while the script waits for the new zvol's node
		mustWrite(t, filepath.Join(root, "film.mkv"), "precious")
		at := filepath.Join(root, newDir, "films")
		t.Setenv("STUB_HOOK", "udevadm:settle")
		t.Setenv("STUB_HOOK_CMD", "mkdir -p '"+at+"' && cp '"+root+"/film.mkv' '"+at+"' && printf '%s' '"+mountLine(t, root, "nvme/films", "/", newDir+"/films")+"' >> '"+filepath.Join(root, "proc/self/mountinfo")+"'")
	}
	const want = "rm -rf /" + newDir + " FAILED (nvme/films is mounted at /" + newDir + "/films"

	root, _ := stubRoot(t)
	mount(t, root)
	t.Setenv("STUB_FAIL", "virsh:define")
	res, _ := runCreate(t, root, tower.CreateSpec{Name: "puck-next", Bytes: 1 << 30, XML: copyXML})
	if got := strings.ReplaceAll(string(res.Stderr), root, ""); res.Exit != 1 || !strings.Contains(got, want) {
		t.Errorf("create: exit %d stderr %q", res.Exit, got)
	}
	still(t, root, newDir+"/films/film.mkv")

	root, _ = stubRoot(t)
	mount(t, root)
	mustWrite(t, filepath.Join(root, "etc/libvirt/qemu/nvram/puck_VARS.fd"), "PUCK-VARS")
	t.Setenv("STUB_DOMAINS", "puck")
	t.Setenv("STUB_DATASETS", "nvme/vms/puck/disk0")
	t.Setenv("STUB_FAIL", "virsh:define")
	res, _ = runCopy(t, root, copyArgs(false))
	if got := strings.ReplaceAll(string(res.Stderr), root, ""); res.Exit != 1 || !strings.Contains(got, want) {
		t.Errorf("copy: exit %d stderr %q", res.Exit, got)
	}
	still(t, root, newDir+"/films/film.mkv")

	root, calls := deleteTailRoot(t)
	addMount(t, root, "nvme/films", "/", oldDir+"/films")
	res, _ = runner.Local{}.Run(context.Background(), tower.ArgvUndoCreate("old", false), nil)
	if got := strings.ReplaceAll(string(res.Stderr), root, ""); res.Exit != 2 || !strings.HasPrefix(got, "REFUSED: nvme/films is mounted at /"+oldDir+"/films") || strings.Contains(calls(), "undefine") {
		t.Errorf("undo of a create: exit %d stderr %q calls %s", res.Exit, got, calls())
	}
	still(t, root, oldDir+"/films/film.mkv")
}

// holdBackupLock holds tower-vm-backup's lock on the fake Tower at root, as a nightly backup does
// for as long as it sends a disk, until the test ends.
func holdBackupLock(t *testing.T, root string) {
	t.Helper()
	lock := filepath.Join(root, tower.BackupLock)
	mustWrite(t, lock, "")
	f, err := os.Open(lock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
}

// zfs destroys no snapshot being sent and promotes no clone of a dataset with one, so neither the tail
// nor a promote starts while the nightly backup runs: the VM is not undefined first, to be left
// with a disk that cannot go.
func TestDeleteRefusedDuringTheNightlyBackup(t *testing.T) {
	const refusal = "REFUSED: the nightly VM backup (tower-vm-backup) is running; try again when it ends\n"
	root, calls := deleteTailRoot(t)
	holdBackupLock(t, root)
	if res := runDeleteTail(t); res.Exit != 2 || string(res.Stderr) != refusal || len(res.Stdout) != 0 {
		t.Fatalf("exit %d stderr %q stdout %q", res.Exit, res.Stderr, res.Stdout)
	}
	still(t, root, oldNV, oldTPM, oldDir)
	res, err := runner.Local{}.Run(context.Background(), tower.ArgvPromote("nvme/vms/new", "old", oldUUID), nil)
	if err != nil || res.Exit != 2 || string(res.Stderr) != refusal {
		t.Fatalf("promote: exit %d err %v stderr %q", res.Exit, err, res.Stderr)
	}
	if c := calls(); strings.Contains(c, "virsh undefine") || strings.Contains(c, "zfs ") {
		t.Fatalf("calls:\n%s", c)
	}
}

// A lock file that cannot be opened is refused in words, before anything runs: the shell itself would
// stop at the redirection, with its own message and exit code, which read as a step that failed.
func TestRefusedWhenTheBackupsLockCannotBeOpened(t *testing.T) {
	for name, argv := range map[string][]string{"delete": tower.ArgvDeleteTail("old", oldUUID, false), "promote": tower.ArgvPromote("nvme/vms/new", "old", oldUUID), "restore": tower.ArgvRestoreDisk(replica, bk, "gw")} {
		root, calls := deleteTailRoot(t)
		t.Setenv("STUB_DATASETS", "nvme/vms|nvme/vms/old|"+replica+"@"+bk)
		if err := os.MkdirAll(filepath.Join(root, tower.BackupLock), 0o755); err != nil { // a directory in its place
			t.Fatal(err)
		}
		res, err := runner.Local{}.Run(context.Background(), argv, nil)
		if err != nil || res.Exit != 2 || string(res.Stderr) != "REFUSED: cannot open "+tower.BackupLock+"\n" || len(res.Stdout) != 0 {
			t.Errorf("%s: exit %d err %v stderr %q stdout %q", name, res.Exit, err, res.Stderr, res.Stdout)
		}
		if c := calls(); strings.Contains(c, "undefine") || strings.Contains(c, "promote") || strings.Contains(c, "create") {
			t.Errorf("%s ran:\n%s", name, c)
		}
	}
}

// What would refuse the delete at its tail refuses it before a promote: the prune after one destroys the
// VM's older snapshots, which a VM that then stays would have lost.
func TestPromoteRefusesWhatTheTailWould(t *testing.T) {
	for name, c := range map[string]struct{ state, source, dir, at, want string }{
		"running":                          {"running", "", "", "", "old is not shut off (running); shut it off and delete it again"},
		"a folder bound in its directory":  {"", "nvme", "/data", oldDir + "/data", "nvme is mounted at /" + oldDir + "/data: unmount it, or give it another mountpoint, first"},
		"a tmpfs in its directory":         {"", "tmpfs", "/", oldDir + "/t", "tmpfs is mounted at /" + oldDir + "/t: unmount it, or give it another mountpoint, first"},
		"a dataset mounted on its TPM's":   {"", "nvme/films", "/", oldTPM + "/m", "nvme/films is mounted at /" + oldTPM + "/m: unmount it, or give it another mountpoint, first"},
		"the VM's own dataset, no refusal": {"", "nvme/vms/old", "/", oldDir, ""},
	} {
		t.Run(name, func(t *testing.T) {
			root, calls := deleteTailRoot(t)
			t.Setenv("STUB_DOMSTATE", c.state)
			if c.at != "" {
				addMount(t, root, c.source, c.dir, c.at)
			}
			for script, argv := range map[string][]string{"promote": tower.ArgvPromote("nvme/vms/new", "old", oldUUID), "tail": tower.ArgvDeleteTail("old", oldUUID, false)} {
				if script == "tail" && c.want == "" {
					continue
				}
				res, err := runner.Local{}.Run(context.Background(), argv, nil)
				if err != nil {
					t.Fatal(err)
				}
				got := strings.ReplaceAll(string(res.Stderr), root, "")
				if c.want == "" && (res.Exit != 0 || got != "") || c.want != "" && (res.Exit != 2 || got != "REFUSED: "+c.want+"\n") {
					t.Errorf("%s: exit %d stderr %q", script, res.Exit, got)
				}
			}
			if c.want != "" && (strings.Contains(calls(), "zfs promote") || strings.Contains(calls(), "undefine")) {
				t.Errorf("calls:\n%s", calls())
			}
		})
	}
}

// A shell or an open file in one of the VM's own mounts, or an open disk, makes zfs destroy fail as
// busy, once the domain is undefined and its NVRAM and TPM state are gone: the promote and the tail
// refuse it first. Only the VM's own mounts are asked about: fuser -m answers for the whole
// filesystem a path is on, which for a folder that is no mount is the pool's.
func TestDeleteRefusesAVMInUse(t *testing.T) {
	const inUse, isOpen = " is in use (process 812 945): close what is open there first", " is open (process 812 945): close it there first"
	for name, c := range map[string]struct {
		source, at string // what is mounted, and where
		volumes    string
		open       string // where fuser finds the processes
		want       string
	}{
		"in its dataset":              {"nvme/vms/old", oldDir, "", oldDir, "/" + oldDir + inUse},
		"in one mounted elsewhere":    {"nvme/vms/old/data", "mnt/nvme/my data", "", "mnt/nvme/my data", "/mnt/nvme/my data" + inUse},
		"in a snapshot":               {"nvme/vms/old@ui-1", oldDir + "/.zfs/snapshot/ui-1", "", oldDir + "/.zfs/snapshot/ui-1", "/" + oldDir + "/.zfs/snapshot/ui-1" + inUse},
		"its disk":                    {"nvme/vms/old", oldDir, "nvme/vms/old/disk0", "dev/zvol/nvme/vms/old/disk0", "nvme/vms/old/disk0" + isOpen},
		"its second disk, with space": {"", "", "nvme/vms/old/disk0|nvme/vms/old/my disk", "dev/zvol/nvme/vms/old/my+disk", "nvme/vms/old/my disk" + isOpen},
		"in the pool, it not mounted": {"nvme", "mnt/nvme", "nvme/vms/old/disk0", oldDir, ""},
		"in another VM's":             {"nvme/vms/old.v2", "mnt/nvme/vms/old.v2", "nvme/vms/old/disk0", "mnt/nvme/vms/old.v2", ""},
	} {
		for script, argv := range map[string][]string{"promote": tower.ArgvPromote("nvme/vms/new", "old", oldUUID), "tail": tower.ArgvDeleteTail("old", oldUUID, false)} {
			t.Run(name+", "+script, func(t *testing.T) {
				root, calls := deleteTailRoot(t)
				real, err := filepath.EvalSymlinks(root)
				if err != nil {
					t.Fatal(err)
				}
				if c.source != "" {
					addMount(t, root, c.source, "/", c.at)
				}
				t.Setenv("STUB_VOLUMES", c.volumes)
				t.Setenv("STUB_OPEN", "812 945")
				t.Setenv("STUB_OPEN_AT", filepath.Join(real, c.open))
				if c.source == "nvme/vms/old" {
					t.Setenv("STUB_HOOK", "zfs:destroy") // which unmounts it
					t.Setenv("STUB_HOOK_CMD", "sed -i '/vms.old /d' '"+filepath.Join(root, "proc/self/mountinfo")+"'")
				}
				res, err := runner.Local{}.Run(context.Background(), argv, nil)
				if err != nil {
					t.Fatal(err)
				}
				got := strings.ReplaceAll(string(res.Stderr), real, "")
				if c.want == "" {
					if res.Exit != 0 || got != "" {
						t.Errorf("exit %d stderr %q", res.Exit, got)
					}
					return
				}
				if res.Exit != 2 || got != "REFUSED: "+c.want+"\n" {
					t.Errorf("exit %d stderr %q, want %q", res.Exit, got, c.want)
				}
				if cl := calls(); strings.Contains(cl, "zfs promote") || strings.Contains(cl, "undefine") || strings.Contains(cl, "destroy") {
					t.Errorf("a refusal changed something:\n%s", cl)
				}
				still(t, root, oldNV, oldTPM, oldDir)
			})
		}
	}
}

// udev reads a zvol that was just written, as by a VM that stops: it is let finish before the look.
func TestDeleteLetsUdevFinish(t *testing.T) {
	_, calls := deleteTailRoot(t)
	t.Setenv("STUB_VOLUMES", "nvme/vms/old/disk0")
	if res := runDeleteTail(t); res.Exit != 0 {
		t.Fatalf("exit %d stderr %s", res.Exit, res.Stderr)
	}
	inOrder(t, calls(), "udevadm settle -t 5\n", "fuser ", "/dev/zvol/nvme/vms/old/disk0\n", "virsh undefine")
}

// virsh undefines no domain with a managed save image or a snapshot of libvirt's: found
// out only at the undefine, it left the VM there without the snapshots its copies' promotes pruned.
func TestDeleteRefusesWhatVirshWouldNotUndefine(t *testing.T) {
	for held, want := range map[string]string{
		"managed-save": "old has a managed save image, with which virsh does not undefine it; start and shut down old, or remove the image (virsh managedsave-remove), first",
		"snapshot":     "old has libvirt snapshots, with which virsh does not undefine it; delete them (virsh snapshot-delete) first",
	} {
		root, calls := deleteTailRoot(t)
		t.Setenv("STUB_LIBVIRT_HAS", held)
		for script, argv := range map[string][]string{"promote": tower.ArgvPromote("nvme/vms/new", "old", oldUUID), "tail": tower.ArgvDeleteTail("old", oldUUID, false)} {
			res, err := runner.Local{}.Run(context.Background(), argv, nil)
			if err != nil || res.Exit != 2 || string(res.Stderr) != "REFUSED: "+want+"\n" {
				t.Errorf("%s, %s: exit %d err %v stderr %q", held, script, res.Exit, err, res.Stderr)
			}
		}
		if c := calls(); strings.Contains(c, "virsh undefine") || strings.Contains(c, "zfs promote") {
			t.Errorf("%s: calls:\n%s", held, c)
		}
		still(t, root, oldNV, oldTPM, oldDir)
	}
}

// virsh undefine --tpm empties what a linked TPM state directory points to, past any check of the
// removal's own: a link there refuses the delete, at a promote as at the tail.
func TestDeleteRefusesALinkedTPMState(t *testing.T) {
	root, calls := deleteTailRoot(t)
	at := filepath.Join(root, oldTPM)
	if err := os.RemoveAll(at); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, "mnt/nvme/tpm/other"), "precious")
	if err := os.Symlink(filepath.Join(root, "mnt/nvme/tpm"), at); err != nil {
		t.Fatal(err)
	}
	for script, argv := range map[string][]string{"promote": tower.ArgvPromote("nvme/vms/new", "old", oldUUID), "tail": tower.ArgvDeleteTail("old", oldUUID, false)} {
		res, err := runner.Local{}.Run(context.Background(), argv, nil)
		if want := "REFUSED: /" + oldTPM + " is a link, and virsh undefine would empty the directory it points to; replace it with that directory, or remove it, first\n"; err != nil || res.Exit != 2 || string(res.Stderr) != want {
			t.Errorf("%s: exit %d err %v stderr %q", script, res.Exit, err, res.Stderr)
		}
	}
	if c := calls(); strings.Contains(c, "undefine") || strings.Contains(c, "zfs promote") {
		t.Errorf("calls:\n%s", c)
	}
	still(t, root, "mnt/nvme/tpm/other", oldNV, oldDir)
}

// With no backup running the promote is zfs's, its failure too.
func TestPromoteScript(t *testing.T) {
	_, calls := deleteTailRoot(t)
	if res, err := (runner.Local{}).Run(context.Background(), tower.ArgvPromote("nvme/vms/a b", "old", oldUUID), nil); err != nil || res.Exit != 0 || !strings.HasSuffix(calls(), "\nzfs promote nvme/vms/a b\n") {
		t.Fatalf("exit %d err %v stderr %q calls %q", res.Exit, err, res.Stderr, calls())
	}
	t.Setenv("STUB_FAIL", "zfs:promote")
	if res, _ := (runner.Local{}).Run(context.Background(), tower.ArgvPromote("nvme/vms/new", "old", oldUUID), nil); res.Exit != 1 || string(res.Stderr) != "stub: zfs promote failed\n" {
		t.Fatalf("exit %d stderr %q", res.Exit, res.Stderr)
	}
}

// A link that drops does not stop the tail half way: once its session is gone, a step it prints
// meets a pipe nobody reads, and it carries on to the end as if it had been read.
func TestDeleteTailOutlivesItsLink(t *testing.T) {
	root, calls := deleteTailRoot(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	argv := tower.ArgvDeleteTail("old", oldUUID, false)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = w, w
	err = cmd.Run()
	w.Close()
	if err != nil {
		t.Fatalf("%v\n%s", err, calls())
	}
	gone(t, root, oldNV, oldTPM, oldDir)
	if log := vmLog(t, root); !strings.HasSuffix(log, " old DELETED\n") {
		t.Fatalf("vm-zvol.log %q", log)
	}
}

// An empty parameter is refused before anything runs: the tail removes directories by them.
func TestDeleteTailRefusesAnEmptyPath(t *testing.T) {
	root, calls := deleteTailRoot(t)
	argv := tower.ArgvDeleteTail("old", oldUUID, false)
	for i := 4; i < 8; i++ {
		a := slices.Clone(argv)
		a[i] = ""
		res, err := runner.Local{}.Run(context.Background(), a, nil)
		if err != nil || res.Exit != 2 || !strings.HasPrefix(string(res.Stderr), "REFUSED: ") {
			t.Fatalf("parameter %d empty: exit %d err %v stderr %s", i-3, res.Exit, err, res.Stderr)
		}
	}
	if c := calls(); c != "" {
		t.Fatalf("calls %s", c)
	}
	still(t, root, oldNV, oldTPM, oldDir)
}

// lines are b's non-empty lines.
func lines(b []byte) []string {
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// deleteScene: nvme/vms/old (shut off) with @p0, @cutover and @ui-1, and nvme/vms/new cloned from @ui-1.
func deleteScene() *tower.State {
	return &tower.State{
		Errors: map[string]string{},
		VMs: []tower.VM{
			{Name: "old", UUID: oldUUID, State: "shut off", Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/old/vdisk1.img"}}},
			{Name: "new", State: "shut off", Disks: []tower.Disk{{Device: "disk", Source: "/mnt/nvme/vms/new/vdisk1.img"}}},
		},
		Datasets: []tower.Dataset{
			{Name: "nvme/vms/old", Mountpoint: "/mnt/nvme/vms/old", Snapshots: []tower.Snapshot{
				{Dataset: "nvme/vms/old", Name: "p0"}, {Dataset: "nvme/vms/old", Name: "cutover"}, {Dataset: "nvme/vms/old", Name: "ui-1"}}},
			{Name: "nvme/vms/new", Mountpoint: "/mnt/nvme/vms/new"},
		},
	}
}

func lockedCalls(f *runnertest.Fake) []string {
	var out []string
	for _, c := range f.Calls() {
		if len(c) > 4 && c[3] == "towerui-lock" {
			out = append(out, strings.Join(c[4:], " "))
		}
	}
	return out
}

// isTail is a locked run of the delete's tail script.
func isTail(argv []string) bool {
	return len(argv) > 7 && argv[3] == "towerui-lock" && argv[7] == "towerui-delete"
}

// deleteFake answers the reads of deleteScene's delete, every command under the lock, and the tail
// with the steps it would print.
func deleteFake(t *testing.T) *runnertest.Fake {
	t.Helper()
	f := &runnertest.Fake{}
	f.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo("nvme/vms/old", "p0")...)
	f.Set(runner.Result{Stdout: []byte("-\n0\n")}, tower.ArgvSnapInfo("nvme/vms/old", "cutover")...)
	f.Set(runner.Result{Stdout: []byte("nvme/vms/new\n0\n")}, tower.ArgvSnapInfo("nvme/vms/old", "ui-1")...)
	f.Set(runner.Result{Stdout: []byte("nvme/vms/new@p0\t10\nnvme/vms/new@cutover\t50\nnvme/vms/new@ui-1\t100\nnvme/vms/new@ui-2\t200\n")}, tower.ArgvListSnapTxg("nvme/vms/new")...)
	f.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		if isTail(argv) {
			return runner.Result{Stdout: []byte("virsh undefine old\nzfs destroy -r nvme/vms/old\n")}, true, nil
		}
		if len(argv) > 3 && argv[3] == "towerui-lock" {
			return runner.Result{}, true, nil
		}
		return runner.Result{}, false, nil
	}
	return f
}

// The promotes and the prunes run from Go, each under the lock on its own; then the tail, once,
// with the deleted VM's layout and its UUID's TPM state. steps lists both, the tail's as it printed them.
func TestDeleteVMPromotesAndPrunes(t *testing.T) {
	f := deleteFake(t)
	steps, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old")
	if err != nil {
		t.Fatalf("%v (steps %q)", err, steps)
	}
	want := []string{
		strings.Join(tower.ArgvPromote("nvme/vms/new", "old", oldUUID), " "),
		"zfs destroy nvme/vms/new@p0",
		"zfs destroy nvme/vms/new@cutover",
		strings.Join(tower.ArgvDeleteTail("old", oldUUID, false), " "),
	}
	if got := lockedCalls(f); !slices.Equal(got, want) {
		t.Fatalf("locked calls %q", got)
	}
	if !slices.Equal(steps, []string{"zfs promote nvme/vms/new", "zfs destroy nvme/vms/new@p0", "zfs destroy nvme/vms/new@cutover",
		"virsh undefine old", "zfs destroy -r nvme/vms/old"}) {
		t.Fatalf("steps %q", steps)
	}
}

// A promote after which the clone does not list the origin snapshot leaves no txg to compare
// with: the delete stops there, before any destroy.
func TestDeleteVMFailsClosedWithoutTheOrigin(t *testing.T) {
	f := deleteFake(t)
	f.Set(runner.Result{Stdout: []byte("nvme/vms/new@p0\t10\nnvme/vms/new@ui-2\t200\n")}, tower.ArgvListSnapTxg("nvme/vms/new")...)
	steps, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old")
	if err == nil {
		t.Fatalf("no error (steps %q)", steps)
	}
	if got := lockedCalls(f); !slices.Equal(got, []string{strings.Join(tower.ArgvPromote("nvme/vms/new", "old", oldUUID), " ")}) {
		t.Fatalf("locked calls %q", got)
	}
}

// The deleted VM's NVRAM path is removed only when no other VM names it as its own <nvram> (the case
// the delete's policy does not cover: a deleted VM with no <nvram> of its own), and only when every
// other VM was read; otherwise the tail is told to keep it. The deleted VM's own read does not count:
// a definition towerui cannot parse is exactly what a create's undo deletes.
func TestDeleteVMKeepsAnNVRAMAnotherVMNames(t *testing.T) {
	nvParam := func(st *tower.State) string {
		t.Helper()
		f := deleteFake(t)
		if _, err := tower.DeleteVM(context.Background(), f, st, "old"); err != nil {
			t.Fatal(err)
		}
		for _, c := range f.Calls() {
			if isTail(c) {
				return c[11]
			}
		}
		t.Fatal("no tail")
		return ""
	}
	if nv := nvParam(deleteScene()); nv != tower.NVRAMPath("old") {
		t.Fatalf("own file: %q", nv)
	}
	st := deleteScene()
	st.VMs[1].NVRAM = tower.NVRAMPath("old")
	if nv := nvParam(st); nv != "-" {
		t.Fatalf("named by new: %q", nv)
	}
	st = deleteScene()
	st.Errors["vm new"] = "libvirt down"
	if nv := nvParam(st); nv != "-" {
		t.Fatalf("new unread: %q", nv)
	}
	st = deleteScene()
	st.Errors["vms"] = "libvirt down"
	if nv := nvParam(st); nv != "-" {
		t.Fatalf("the VMs unread: %q", nv)
	}
	st = deleteScene()
	st.Errors["vm old"] = "unparseable definition"
	if nv := nvParam(st); nv != tower.NVRAMPath("old") {
		t.Fatalf("old itself unread: %q", nv)
	}
}

// The tail's own refusal (the VM is not shut off on Tower) is told apart: nothing of the VM itself
// was touched, so a delete once it is shut off picks up where this one stopped.
func TestDeleteRefused(t *testing.T) {
	f := deleteFake(t)
	prev := f.Func
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if isTail(argv) {
			return runner.Result{Exit: 2, Stderr: []byte("REFUSED: old is not shut off (running); shut it off and delete it again\n")}, true, nil
		}
		return prev(ctx, argv)
	}
	if _, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old"); !tower.DeleteRefused(err) {
		t.Fatalf("err %v", err)
	}
	for _, err := range []error{
		nil, tower.ErrBusy, errors.New("REFUSED"),
		&tower.CmdError{Argv: tower.ArgvDeleteTail("old", "", false), Exit: 1, Stderr: "FAILED at virsh undefine old: x"},
		&tower.CmdError{Argv: tower.ArgvPromote("nvme/vms/new", "old", oldUUID), Exit: 1, Stderr: "cannot promote"},
	} {
		if tower.DeleteRefused(err) {
			t.Errorf("%v reads as the tail's refusal", err)
		}
	}
}

// A failure stops the sequence: a promote that fails leaves the tail unrun, and a tail that fails
// is reported with its own error and the steps it printed, the failed one last.
func TestDeleteVMStopsAtFailure(t *testing.T) {
	f := deleteFake(t)
	f.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		if isTail(argv) {
			return runner.Result{Exit: 1, Stdout: []byte("virsh undefine old\n"), Stderr: []byte("FAILED at virsh undefine old: error: no such domain\n")}, true, nil
		}
		if len(argv) > 3 && argv[3] == "towerui-lock" {
			return runner.Result{}, true, nil
		}
		return runner.Result{}, false, nil
	}
	steps, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old")
	var ce *tower.CmdError
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), "FAILED at virsh undefine old: error: no such domain") || steps[len(steps)-1] != "virsh undefine old" {
		t.Fatalf("err %v steps %q", err, steps)
	}

	f = deleteFake(t)
	prev := f.Func
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if len(argv) > 5 && argv[3] == "towerui-lock" && slices.Contains(argv, "towerui-promote") {
			return runner.Result{Exit: 1, Stderr: []byte("cannot promote")}, true, nil
		}
		return prev(ctx, argv)
	}
	steps, err = tower.DeleteVM(context.Background(), f, deleteScene(), "old")
	if !errors.As(err, &ce) || !slices.Equal(steps, []string{"zfs promote nvme/vms/new"}) || slices.ContainsFunc(f.Calls(), isTail) {
		t.Fatalf("err %v steps %q calls %q", err, steps, lockedCalls(f))
	}
}

// A promote refused during the nightly backup did not run: nothing did, so nothing is listed as done.
func TestDeleteVMPromoteRefused(t *testing.T) {
	f := deleteFake(t)
	prev := f.Func
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if slices.Contains(argv, "towerui-promote") {
			return runner.Result{Exit: 2, Stderr: []byte("REFUSED: the nightly VM backup (tower-vm-backup) is running; try again when it ends\n")}, true, nil
		}
		return prev(ctx, argv)
	}
	steps, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old")
	if !tower.DeleteRefused(err) || len(steps) != 0 || slices.ContainsFunc(f.Calls(), isTail) {
		t.Fatalf("err %v steps %q", err, steps)
	}
}

// Another action holding Tower's lock refuses the tail as busy before any of it runs, and nothing
// is retried from Go.
// Nor is a promote, or a prune after one, that found another action on Tower, or that never reached
// Tower. One whose end was not seen may have run, and is listed.
func TestDeleteVMStepsLeaveOutWhatDidNotRun(t *testing.T) {
	const promote, p0, cutover = "zfs promote nvme/vms/new", "zfs destroy nvme/vms/new@p0", "zfs destroy nvme/vms/new@cutover"
	for at, ran := range map[string][]string{"towerui-promote": {promote}, "nvme/vms/new@p0": {promote, p0}, "nvme/vms/new@cutover": {promote, p0, cutover}} {
		for name, c := range map[string]struct {
			res       runner.Result
			err, want error
			listed    bool
		}{
			"busy":       {runner.Result{Exit: tower.BusyExit}, nil, tower.ErrBusy, false},
			"never sent": {runner.Result{}, runner.ErrTransport, runner.ErrTransport, false},
			"unseen":     {runner.Result{}, runner.ErrStillRunning, runner.ErrStillRunning, true},
		} {
			f := deleteFake(t)
			prev := f.Func
			f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
				if slices.Contains(argv, at) {
					return c.res, true, c.err
				}
				return prev(ctx, argv)
			}
			want := ran
			if !c.listed {
				want = ran[:len(ran)-1]
			}
			steps, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old")
			if !errors.Is(err, c.want) || !slices.Equal(steps, want) || slices.ContainsFunc(f.Calls(), isTail) {
				t.Errorf("%s %s: err %v steps %q, want %q", at, name, err, steps, want)
			}
		}
	}
}

func TestDeleteVMTailBusy(t *testing.T) {
	f := deleteFake(t)
	prev := f.Func
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if isTail(argv) {
			return runner.Result{Exit: tower.BusyExit}, true, nil
		}
		return prev(ctx, argv)
	}
	steps, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old")
	if !errors.Is(err, tower.ErrBusy) || steps[len(steps)-1] != "zfs destroy nvme/vms/new@cutover" {
		t.Fatalf("err %v steps %q", err, steps)
	}
	if n := len(slices.DeleteFunc(f.Calls(), func(c []string) bool { return !isTail(c) })); n != 1 {
		t.Fatalf("%d tails", n)
	}
}

// A tail that Tower never answered (the link failed or the budget ran out) may have run in part:
// steps says so rather than leave it out. One that was never sent did nothing, and is left out.
func TestDeleteVMTailUnanswered(t *testing.T) {
	f := deleteFake(t)
	answer := runner.ErrStillRunning
	prev := f.Func
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		if isTail(argv) {
			return runner.Result{}, true, answer
		}
		return prev(ctx, argv)
	}
	steps, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old")
	if !errors.Is(err, runner.ErrTransport) || !strings.Contains(steps[len(steps)-1], "virsh undefine old, rm -f /etc/libvirt/qemu/nvram/old_VARS.fd, rm -rf /var/lib/libvirt/swtpm/"+oldUUID+", zfs destroy -r nvme/vms/old and rm -rf /mnt/nvme/vms/old, some or none of them (Tower did not answer)") {
		t.Fatalf("err %v steps %q", err, steps)
	}
	answer = runner.ErrTransport
	if steps, err := tower.DeleteVM(context.Background(), f, deleteScene(), "old"); !errors.Is(err, runner.ErrTransport) || steps[len(steps)-1] != "zfs destroy nvme/vms/new@cutover" {
		t.Fatalf("never sent: err %v steps %q", err, steps)
	}
}
