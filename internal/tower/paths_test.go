package tower_test

import (
	"testing"

	"github.com/gllera/towerui/internal/tower"
)

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		p, dir string
		want   bool
	}{
		{"/mnt/hdd/tank", "/mnt/hdd/tank", true},
		{"/mnt/hdd/tank/x", "/mnt/hdd/tank", true},
		{"/mnt/hdd/tank/x/y", "/mnt/hdd/tank", true},
		{"/mnt/hdd/tankx", "/mnt/hdd/tank", false},
		{"/mnt/hdd/tankx/y", "/mnt/hdd/tank", false},
		{"/mnt/hdd", "/mnt/hdd/tank", false},
		{"/mnt/hdd/tank/", "/mnt/hdd/tank", true},  // a trailing slash on p is still at or below dir
		{"/mnt/hdd/tank", "/mnt/hdd/tank/", false}, // dir is taken as given: trim it first
		{"/mnt/hdd/tank/x", "/mnt/hdd/tank/", false},
		{"nvme/vms/puck", "nvme/vms/puck", true},
		{"nvme/vms/puck/disk0", "nvme/vms/puck", true},
		{"nvme/vms/puck.v2", "nvme/vms/puck", false},
		{"", "", true},
		{"nvme", "", false},
	} {
		if got := tower.Within(c.p, c.dir); got != c.want {
			t.Errorf("Within(%q, %q) = %v, want %v", c.p, c.dir, got, c.want)
		}
	}
}
