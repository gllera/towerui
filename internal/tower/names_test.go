package tower

import (
	"strings"
	"testing"
)

func TestValidNames(t *testing.T) {
	cases := []struct {
		name  string
		check func(string) error
		in    string
		ok    bool
	}{
		{"vm", ValidVM, "puck.v2", true},
		{"vm", ValidVM, "Desktop 11", true},
		{"vm", ValidVM, "gateway", true},
		{"vm", ValidVM, "", false},
		{"vm", ValidVM, "-x", false},
		{"vm", ValidVM, "Desktop 11 ", false},
		{"vm", ValidVM, "$(id)", false},
		{"vm", ValidVM, "a;b", false},
		{"vm", ValidVM, "a/b", false},
		{"vm", ValidVM, "a\nb", false},
		{"dataset", ValidDataset, "nvme", true},
		{"dataset", ValidDataset, "nvme/vms/Desktop 11", true},
		{"dataset", ValidDataset, "hdd/backups/nvme", true},
		{"dataset", ValidDataset, "tank/x", false},
		{"dataset", ValidDataset, "nvme/", false},
		{"dataset", ValidDataset, "nvme/../hdd", false},
		{"dataset", ValidDataset, "nvme/vms@x", false},
		{"dataset", ValidDataset, "nvme/$(id)", false},
		{"snapshot", ValidSnapshot, "ui-20261010-1200", true},
		{"snapshot", ValidSnapshot, "cutover-prev", true},
		{"snapshot", ValidSnapshot, "", false},
		{"snapshot", ValidSnapshot, "a b", false},
		{"snapshot", ValidSnapshot, "a@b", false},
		{"pool", ValidPool, "nvme", true},
		{"pool", ValidPool, "Nvme", false},
		{"pool", ValidPool, "-x", false},
		{"update", ValidUpdateID, "toweros-20261007.2", true},
		{"update", ValidUpdateID, "toweros-2026107.2", false},
		{"update", ValidUpdateID, "toweros-20261007.2/../x", false},
	}
	for _, c := range cases {
		if err := c.check(c.in); (err == nil) != c.ok {
			t.Errorf("%s %q: err=%v, want ok=%v", c.name, c.in, err, c.ok)
		}
	}
}

func TestHumanBytes(t *testing.T) {
	for in, want := range map[uint64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KiB", 31457280 * 1024: "30.0 GiB", 23983097380864: "21.8 TiB"} {
		if got := HumanBytes(in); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestValidNewDatasetPart(t *testing.T) {
	for _, ok := range []string{"data", "a.b_c-d", "X1"} {
		if err := ValidNewDatasetPart(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "with space", "a/b", ".", "..", "-lead", "a@b", strings.Repeat("x", 65)} {
		if err := ValidNewDatasetPart(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
