package tower

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Scan struct {
	Text    string  // the "scan:" line, continuation lines joined with "; "
	Kind    string  // "scrub", "resilver" or "none"
	Active  bool    // in progress (not paused)
	Paused  bool    // a paused scrub
	Percent float64 // -1 when unknown
	ToGo    string  // "00:40:46", "4d 8h" for a day or more, "" when unknown

	// The last scan, from a finished, canceled or paused line, and a running scan's start; zero
	// values when the line says nothing ("none requested", a shape we do not know).
	At       time.Time     // when it finished, was canceled, has been paused since, or (running) started
	Took     time.Duration // how long a finished scan ran; 0 when unknown
	Repaired string        // what a finished scan repaired, as zpool prints it ("0B", "1.5M")
	Errors   int           // a finished scan's error count; -1 when unknown
	Canceled bool          // "scrub canceled on …"
}

type Pool struct {
	Name        string
	Size, Alloc uint64
	Frag, Cap   int // percent; Frag is -1 when zpool prints "-"
	Health      string
	Errors      string
	Scan        Scan
}

type PoolStatus struct {
	Scan   Scan
	Errors string
}

func lines(b []byte) []string {
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func pu(s string) (uint64, error) { return strconv.ParseUint(s, 10, 64) }

// ParseZpoolList parses `zpool list -Hp`.
func ParseZpoolList(b []byte) ([]Pool, error) {
	var pools []Pool
	for _, line := range lines(b) {
		f := strings.Split(line, "\t")
		if len(f) < 10 {
			return nil, fmt.Errorf("zpool list: %d fields in %q", len(f), line)
		}
		p := Pool{Name: f[0], Health: f[9], Frag: -1}
		var err error
		if p.Size, err = pu(f[1]); err != nil {
			return nil, fmt.Errorf("zpool list %s size: %w", f[0], err)
		}
		if p.Alloc, err = pu(f[2]); err != nil {
			return nil, fmt.Errorf("zpool list %s alloc: %w", f[0], err)
		}
		if f[6] != "-" {
			if p.Frag, err = strconv.Atoi(f[6]); err != nil {
				return nil, fmt.Errorf("zpool list %s frag: %w", f[0], err)
			}
		}
		if p.Cap, err = strconv.Atoi(f[7]); err != nil {
			return nil, fmt.Errorf("zpool list %s cap: %w", f[0], err)
		}
		pools = append(pools, p)
	}
	return pools, nil
}

var (
	hdrRe  = regexp.MustCompile(`^ *([a-z]+): ?(.*)$`)
	pctRe  = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)% done`)
	togoRe = regexp.MustCompile(`([0-9][^,]*) to go`)
	// "scrub repaired 0B in 07:32:17 with 0 errors on Tue Oct  6 09:36:01 2026", and for a day or
	// more "… in 1 days 02:56:42 with …"
	// (older zfs: "scrub repaired 0 in 7h32m with 0 errors on …"); resilvers say "resilvered 1.5G in …".
	doneRe = regexp.MustCompile(`^(?:scrub repaired|resilvered) (\S+) in ((?:[0-9]+ days )?\S+) with ([0-9]+) errors on (.+)$`)
	// "scrub canceled on Sat Oct 10 10:00:00 2026", "scrub paused since Sat Oct 10 10:20:00 2026",
	// "scrub in progress since Sat Oct 10 10:00:00 2026"
	whenRe = regexp.MustCompile(`^(?:scrub|resilver) (canceled on|paused since|in progress since) ([^;]+)`)
)

// ParseZpoolStatus parses `zpool status -p`. Header lines start with spaces ("  pool: x"),
// continuation lines with a tab; anything it does not know is skipped.
func ParseZpoolStatus(b []byte) (map[string]PoolStatus, error) {
	out := map[string]PoolStatus{}
	var cur string
	var st PoolStatus
	inScan := false
	flush := func() {
		if cur != "" {
			st.Scan = finishScan(st.Scan)
			out[cur] = st
		}
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "\t") {
			if inScan {
				st.Scan.Text += "; " + strings.TrimSpace(line)
			}
			continue
		}
		m := hdrRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		inScan = false
		switch m[1] {
		case "pool":
			flush()
			cur, st = m[2], PoolStatus{}
		case "scan":
			st.Scan.Text, inScan = m[2], true
		case "errors":
			st.Errors = m[2]
		}
	}
	flush()
	if len(out) == 0 && strings.TrimSpace(string(b)) != "" {
		return nil, fmt.Errorf("zpool status: no pools found")
	}
	return out, nil
}

func finishScan(s Scan) Scan {
	s.Percent, s.Errors = -1, -1
	switch {
	case strings.HasPrefix(s.Text, "scrub"):
		s.Kind = "scrub"
	case strings.HasPrefix(s.Text, "resilver"):
		s.Kind = "resilver"
	default:
		s.Kind = "none"
	}
	s.Paused = strings.Contains(s.Text, "paused")
	s.Active = strings.Contains(s.Text, "in progress") && !s.Paused
	if m := pctRe.FindStringSubmatch(s.Text); m != nil {
		s.Percent, _ = strconv.ParseFloat(m[1], 64)
	}
	if m := togoRe.FindStringSubmatch(s.Text); m != nil {
		s.ToGo = m[1]
		if d := parseScanDuration(m[1]); d >= 24*time.Hour { // zpool's "4 days 08:12:33"
			s.ToGo = fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
		}
	}
	if m := doneRe.FindStringSubmatch(s.Text); m != nil {
		s.Repaired, s.Took, s.At = m[1], parseScanDuration(m[2]), parseScanTime(m[4])
		s.Errors, _ = strconv.Atoi(m[3])
	} else if m := whenRe.FindStringSubmatch(s.Text); m != nil {
		s.Canceled, s.At = m[1] == "canceled on", parseScanTime(m[2])
	}
	return s
}

// parseScanTime reads zpool's ctime-style stamp ("Tue Oct  6 09:36:01 2026") in Tower's zone,
// which is taken to be ours; zero when it does not parse.
func parseScanTime(s string) time.Time {
	t, err := time.ParseInLocation(time.ANSIC, strings.TrimSpace(s), time.Local)
	if err != nil {
		return time.Time{}
	}
	return t
}

// parseScanDuration reads "07:32:17", "1 days 02:56:42" (zpool's words from a day on) or the older
// "7h32m"; 0 when none.
func parseScanDuration(s string) time.Duration {
	if days, rest, ok := strings.Cut(s, " days "); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0
		}
		return time.Duration(n)*24*time.Hour + parseScanDuration(rest)
	}
	if f := strings.Split(s, ":"); len(f) == 3 {
		h, e1 := strconv.Atoi(f[0])
		m, e2 := strconv.Atoi(f[1])
		sec, e3 := strconv.Atoi(f[2])
		if e1 == nil && e2 == nil && e3 == nil {
			return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec)*time.Second
		}
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0
	}
	return d
}
