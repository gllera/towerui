package health

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const good = `tower-health 1
now 1791586947
host Tower
os toweros toweros-20261007.2
oom_kill 0
mce_lines 0
zpool_x healthy
pool hdd ONLINE 7539624185856 16306034241536 -
pool nvme ONLINE 1311419354960 2557431876384 -
boot_trial none
early ok
last_shutdown clean
pstore_records 0
watchdog watchdog0 active nowayout=1 timeout=360 daemon=1 identity=Software_Watchdog
smart ata-ST24000NM002H-3KS133_ZZZ00000 ata 1791585927 ok health=PASSED temp=34
smart nvme-Corsair_MP600_PRO_XT_00000000000000000000 nvme 1791585927 ok health=PASSED temp=34
end
`

func TestVerdictOK(t *testing.T) {
	r, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if ok, reasons := r.Verdict(time.Unix(1791586947+30, 0)); !ok || len(reasons) != 0 {
		t.Fatalf("got %v %q", ok, reasons)
	}
}

// A disk asleep (smartctl -n standby, exit 2) is reported as "standby" with no values: healthy, as
// srv-watchdog judges it; any other state is a reason.
func TestVerdictSmartStandby(t *testing.T) {
	asleep := strings.Replace(good, "1791585927 ok health=PASSED temp=34\nsmart nvme", "1791585927 standby\nsmart nvme", 1)
	r, err := Parse([]byte(asleep))
	if err != nil {
		t.Fatal(err)
	}
	if ok, reasons := r.Verdict(time.Unix(1791586947+30, 0)); !ok || len(reasons) != 0 {
		t.Fatalf("standby: got %v %q", ok, reasons)
	}
	r, err = Parse([]byte(strings.Replace(asleep, "1791585927 standby", "1791585927 error rc=4", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if ok, reasons := r.Verdict(time.Unix(1791586947+30, 0)); ok || !slices.Contains(reasons, "smart ata-ST24000NM002H-3KS133_ZZZ00000 error") {
		t.Fatalf("error: got %v %q", ok, reasons)
	}
}

// "ok" says that smartctl answered; the disk's own verdict is the health value after it. The failing
// lines are the ones towerOS's test of tower-health expects of a failing disk of each class.
func TestVerdictDiskHealth(t *testing.T) {
	const ata, nvme = "ata-ST24000NM002H-3KS133_ZZZ00000", "nvme-Corsair_MP600_PRO_XT_00000000000000000000"
	for _, tc := range []struct{ name, old, new, want string }{
		{"ata", ata + " ata 1791585927 ok health=PASSED temp=34",
			ata + " ata 1791585927 ok health=FAILED! temp=47 realloc=8 pending=? offline_unc=0 selftest=fail", "smart " + ata + " health FAILED!"},
		{"nvme", nvme + " nvme 1791585927 ok health=PASSED temp=34",
			nvme + " nvme 1791585927 ok health=FAILED! temp=71 media_err=1234 crit_warn=0x04 spare=3 spare_thresh=10 used_pct=101 selftest=none", "smart " + nvme + " health FAILED!"},
		{"no health value", ata + " ata 1791585927 ok health=PASSED temp=34", ata + " ata 1791585927 ok temp=34", "smart " + ata + " health missing"},
	} {
		r, err := Parse([]byte(strings.Replace(good, tc.old, tc.new, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if ok, reasons := r.Verdict(time.Unix(1791586947+30, 0)); ok || !slices.Equal(reasons, []string{tc.want}) {
			t.Errorf("%s: got %v %q, want %q", tc.name, ok, reasons, tc.want)
		}
	}
	// a host whose SMART another monitor reads (the module's smart = off) has no smart line at all
	var none strings.Builder
	for l := range strings.Lines(good) {
		if !strings.HasPrefix(l, "smart ") {
			none.WriteString(l)
		}
	}
	r, err := Parse([]byte(none.String()))
	if err != nil {
		t.Fatal(err)
	}
	if ok, reasons := r.Verdict(time.Unix(1791586947+30, 0)); !ok || len(reasons) != 0 {
		t.Errorf("no smart line: got %v %q, want healthy", ok, reasons)
	}
}

func TestVerdictProblems(t *testing.T) {
	bad := strings.NewReplacer(
		"zpool_x healthy", "zpool_x degraded",
		"pool hdd ONLINE", "pool hdd DEGRADED",
		"early ok", "early fail",
		"last_shutdown clean", "last_shutdown unclean",
		"pstore_records 0", "pstore_records 2",
		"oom_kill 0", "oom_kill 1",
		"watchdog0 active", "watchdog0 inactive",
		"1791585927 ok health=PASSED temp=34\nsmart nvme", "1791585927 error rc=2\nsmart nvme",
	).Replace(good)
	r, err := Parse([]byte(bad))
	if err != nil {
		t.Fatal(err)
	}
	ok, reasons := r.Verdict(time.Unix(1791586947+600, 0))
	if ok {
		t.Fatal("want not ok")
	}
	for _, want := range []string{"report is 10m0s old", "zpool_x degraded", "pool hdd DEGRADED", "early fail", "last_shutdown unclean",
		"pstore_records 2", "oom_kill 1", "watchdog not active", "smart ata-ST24000NM002H-3KS133_ZZZ00000 error"} {
		if !slices.Contains(reasons, want) {
			t.Errorf("missing reason %q in %q", want, reasons)
		}
	}
}

// A finished trial boot is healthy, a fresh pending one too; a stuck or unreadable one is not.
func TestVerdictBootTrial(t *testing.T) {
	cases := map[string]string{
		"boot_trial toweros-20261015.1+2-1.conf done":                   "",
		"boot_trial toweros-20261015.1+2-1.conf pending\nuptime_s 120":  "",
		"boot_trial toweros-20261015.1+2-1.conf pending\nuptime_s 1200": "trial toweros-20261015.1+2-1.conf not blessed after 15m0s (up 20m0s)",
		"boot_trial toweros-20261015.1+2-1.conf pending":                "trial toweros-20261015.1+2-1.conf pending, uptime unknown",
		"boot_trial ?": "boot_trial ?",
		"boot_trial toweros-20261015.1+2-1.conf ?": "boot_trial toweros-20261015.1+2-1.conf ?",
	}
	for line, want := range cases {
		r, err := Parse([]byte(strings.Replace(good, "boot_trial none", line, 1)))
		if err != nil {
			t.Fatal(err)
		}
		ok, reasons := r.Verdict(time.Unix(1791586947+30, 0))
		switch {
		case want == "" && (!ok || len(reasons) != 0):
			t.Errorf("%q: got %v %q, want healthy", line, ok, reasons)
		case want != "" && (ok || !slices.Contains(reasons, want)):
			t.Errorf("%q: got %v %q, want %q", line, ok, reasons, want)
		}
	}
}

func TestParseRejectsTruncated(t *testing.T) {
	if _, err := Parse([]byte("tower-health 1\nnow 1\n")); err == nil {
		t.Fatal("no end line must fail")
	}
	if _, err := Parse([]byte("garbage\nend\n")); err == nil {
		t.Fatal("bad header must fail")
	}
}

func TestVerdictMinimalFailsClosed(t *testing.T) {
	r, err := Parse([]byte("tower-health 1\nnow 1791586947\nend\n"))
	if err != nil {
		t.Fatal(err)
	}
	ok, reasons := r.Verdict(time.Unix(1791586947, 0))
	if ok {
		t.Fatal("minimal report must not pass")
	}
	for _, want := range []string{"zpool_x missing", "early missing", "last_shutdown missing", "pstore_records missing",
		"oom_kill missing", "mce_lines missing", "boot_trial missing", "no pool lines", "watchdog not active"} {
		if !slices.Contains(reasons, want) {
			t.Errorf("missing reason %q in %q", want, reasons)
		}
	}
}
