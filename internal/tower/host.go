package tower

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Host struct {
	MemTotalKiB, MemAvailKiB uint64
	ARCSize, ARCMin          uint64 // bytes
	TowerOSID                string
	Uptime                   time.Duration
	NCPU                     int // online CPUs from /sys/devices/system/cpu/online; 0 when not read
}

// Headroom is the memory a starting VM can count on, in bytes:
// MemAvailable plus the ARC above its floor (the ARC shrinks to c_min under pressure).
func (h Host) Headroom() uint64 {
	n := h.MemAvailKiB * 1024
	if h.ARCSize > h.ARCMin {
		n += h.ARCSize - h.ARCMin
	}
	return n
}

var (
	uptimeRe  = regexp.MustCompile(`^([0-9]+)\.[0-9]+ [0-9.]+$`)
	cpuListRe = regexp.MustCompile(`^[0-9]+(-[0-9]+)?(,[0-9]+(-[0-9]+)?)*$`)
)

// cpuCount counts the CPUs in a kernel cpulist such as "0-3,8-11".
func cpuCount(list string) int {
	n := 0
	for _, part := range strings.Split(list, ",") {
		lo, hi, ok := strings.Cut(part, "-")
		a, _ := strconv.Atoi(lo)
		b := a
		if ok {
			b, _ = strconv.Atoi(hi)
		}
		if b >= a {
			n += b - a + 1
		}
	}
	return n
}

// ParseHost parses `cat /proc/meminfo /proc/spl/kstat/zfs/arcstats /etc/toweros-manifest /proc/uptime /sys/devices/system/cpu/online`.
// It fails closed: MemTotal, MemAvailable, the ARC size and the ARC c_min must all be present
// and parse, because Headroom built from a missing c_min would count the whole ARC as free.
func ParseHost(b []byte) (Host, error) {
	var h Host
	var total, avail, size, cmin bool
	var base, id string // TowerOSID is the booted base build: the manifest's TOWEROS_BASE, else its TOWEROS_ID (a host from before R174)
	for _, l := range lines(b) {
		f := strings.Fields(l)
		var err error
		switch {
		case len(f) >= 2 && f[0] == "MemTotal:":
			if h.MemTotalKiB, err = pu(f[1]); err != nil {
				return Host{}, fmt.Errorf("host MemTotal: %w", err)
			}
			total = true
		case len(f) >= 2 && f[0] == "MemAvailable:":
			if h.MemAvailKiB, err = pu(f[1]); err != nil {
				return Host{}, fmt.Errorf("host MemAvailable: %w", err)
			}
			avail = true
		case len(f) == 3 && f[0] == "size" && f[1] == "4":
			if h.ARCSize, err = pu(f[2]); err != nil {
				return Host{}, fmt.Errorf("host ARC size: %w", err)
			}
			size = true
		case len(f) == 3 && f[0] == "c_min" && f[1] == "4":
			if h.ARCMin, err = pu(f[2]); err != nil {
				return Host{}, fmt.Errorf("host ARC c_min: %w", err)
			}
			cmin = true
		case strings.HasPrefix(l, "TOWEROS_BASE="):
			base = strings.Trim(strings.TrimPrefix(l, "TOWEROS_BASE="), `"'`)
		case strings.HasPrefix(l, "TOWEROS_ID="):
			id = strings.Trim(strings.TrimPrefix(l, "TOWEROS_ID="), `"'`)
		default:
			if m := uptimeRe.FindStringSubmatch(l); m != nil {
				s, _ := strconv.ParseInt(m[1], 10, 64)
				h.Uptime = time.Duration(s) * time.Second
			} else if l = strings.TrimSpace(l); cpuListRe.MatchString(l) {
				h.NCPU = cpuCount(l)
			}
		}
	}
	switch {
	case !total:
		return Host{}, errors.New("host: no MemTotal in /proc/meminfo")
	case !avail || h.MemAvailKiB == 0:
		return Host{}, errors.New("host: no MemAvailable in /proc/meminfo")
	case !size:
		return Host{}, errors.New("host: no ARC size in arcstats")
	case !cmin:
		return Host{}, errors.New("host: no ARC c_min in arcstats")
	}
	h.TowerOSID = cmp.Or(base, id)
	return h, nil
}
