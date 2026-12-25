// Package health reads the host's copy of Tower's tower-health report
// (~/.local/state/srv-watchdog/tower-health.report by default, written by a feed every 60 s).
package health

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Report struct {
	Now   time.Time           // when Tower wrote it
	Lines map[string][]string // key → the rest of each line with that key
}

func Parse(b []byte) (*Report, error) {
	ls := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(ls) < 2 || ls[0] != "tower-health 1" || ls[len(ls)-1] != "end" {
		return nil, errors.New("tower-health report: not a complete v1 report")
	}
	r := &Report{Lines: map[string][]string{}}
	for _, l := range ls[1 : len(ls)-1] {
		k, v, _ := strings.Cut(l, " ")
		r.Lines[k] = append(r.Lines[k], v)
	}
	now, err := strconv.ParseInt(r.first("now"), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("tower-health report: now: %w", err)
	}
	r.Now = time.Unix(now, 0)
	return r, nil
}

func Load(path string) (*Report, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

func (r *Report) first(k string) string {
	if v := r.Lines[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// Verdict summarises the report for the UI. The watchdog that reads the same report stays the authority (it alerts).
func (r *Report) Verdict(now time.Time) (bool, []string) {
	var reasons []string
	if age := now.Sub(r.Now); age > 3*time.Minute {
		reasons = append(reasons, fmt.Sprintf("report is %s old", age.Round(time.Second)))
	}
	// Fail closed: an absent or empty key is a reason, not a pass.
	checks := []struct{ key, want string }{
		{"zpool_x", "healthy"}, {"early", "ok"}, {"last_shutdown", "clean"},
		{"pstore_records", "0"}, {"oom_kill", "0"}, {"mce_lines", "0"},
	}
	for _, c := range checks {
		switch v := r.first(c.key); {
		case v == "":
			reasons = append(reasons, c.key+" missing")
		case v != c.want:
			reasons = append(reasons, c.key+" "+v)
		}
	}
	if why := r.bootTrial(); why != "" {
		reasons = append(reasons, why)
	}
	if len(r.Lines["pool"]) == 0 {
		reasons = append(reasons, "no pool lines")
	}
	for _, p := range r.Lines["pool"] {
		if f := strings.Fields(p); len(f) >= 2 && f[1] != "ONLINE" {
			reasons = append(reasons, "pool "+f[0]+" "+f[1])
		}
	}
	if w := r.first("watchdog"); !strings.Contains(" "+w+" ", " active ") {
		reasons = append(reasons, "watchdog not active")
	}
	// "standby" is a sleeping disk that smartctl -n standby left asleep (the hdd disks spin down,
	// 2026-10-19): not a fault, as srv-watchdog judges it, which keeps the values it last read awake.
	// "ok" says only that smartctl answered: the disk's own verdict is the health value after it.
	for _, s := range r.Lines["smart"] {
		f := strings.Fields(s)
		if len(f) < 4 || f[3] == "standby" {
			continue
		}
		if f[3] != "ok" {
			reasons = append(reasons, "smart "+f[0]+" "+f[3])
			continue
		}
		verdict := "missing"
		for _, kv := range f[4:] {
			if v, ok := strings.CutPrefix(kv, "health="); ok {
				verdict = v
			}
		}
		if verdict != "PASSED" {
			reasons = append(reasons, "smart "+f[0]+" health "+verdict)
		}
	}
	return len(reasons) == 0, reasons
}

// trialMax is how long a counted trial boot may stay unblessed, as srv-watchdog's TOWER_TRIAL_MAX_S.
const trialMax = 15 * time.Minute

// bootTrial judges the boot_trial line as the watchdog does: "none" (not a counted boot) and
// "<entry> done" (the trial succeeded and bless renamed the entry) are fine; "<entry> pending"
// is fine until the boot is trialMax old; anything else ("?", an unreadable stick) is a reason.
func (r *Report) bootTrial() string {
	v := r.first("boot_trial")
	f := strings.Fields(v)
	switch {
	case v == "":
		return "boot_trial missing"
	case v == "none", len(f) == 2 && f[1] == "done":
		return ""
	case len(f) == 2 && f[1] == "pending":
		up, err := strconv.ParseInt(r.first("uptime_s"), 10, 64)
		switch {
		case err != nil:
			return "trial " + f[0] + " pending, uptime unknown"
		case time.Duration(up)*time.Second > trialMax:
			return fmt.Sprintf("trial %s not blessed after %s (up %s)", f[0], trialMax, (time.Duration(up) * time.Second).Round(time.Minute))
		}
		return ""
	}
	return "boot_trial " + v
}
