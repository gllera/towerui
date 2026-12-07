package tower

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// UpdatesDir is where the operator stages towerOS versions: <id>/ plus <id>.smoke.
const UpdatesDir = "/mnt/hdd/backups/toweros"

// ArgvUpdates lists UpdatesDir. A towerOS without the directory (a fresh install, or one whose hdd
// pool is not imported) has nothing staged: the listing is empty, not a failure. A directory ls
// cannot read still fails.
var ArgvUpdates = []string{"sh", "-c", `[ ! -e "$1" ] || ls -1p "$1"`, "towerui-updates", UpdatesDir}

// ArgvHostConf reads the host facts towerOS renders at build; its UPDATE_GATE says whether
// tower-update installs a version without a smoke stamp.
var ArgvHostConf = []string{"cat", "/etc/toweros/host.conf"}

type UpdateEntry struct {
	ID      string
	Smoke   bool // <id>.smoke exists (tower-update still checks its hash)
	Ungated bool // the host installs it without a smoke stamp: its host.conf says UPDATE_GATE=none
	Booted  bool
}

// ParseUpdateGate is the update gate host.conf declares, read as tower-update reads it (sed -n
// 's/^UPDATE_GATE=//p' | tail -n 1 | tr -d "\"'"): the last line that starts UPDATE_GATE=, every
// quote removed and nothing else trimmed; "" when there is none.
func ParseUpdateGate(b []byte) string {
	gate := ""
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "UPDATE_GATE="); ok {
			gate = v
		}
	}
	return strings.NewReplacer(`"`, "", "'", "").Replace(gate)
}

// ungate marks every entry Ungated when hostConf, the host.conf read, succeeded and declares the
// gate none. A host.conf that could not be read keeps the smoke stamp required, as tower-update
// does.
func ungate(ups []UpdateEntry, hostConf []byte, err error) []UpdateEntry {
	if err == nil && ParseUpdateGate(hostConf) == "none" {
		for i := range ups {
			ups[i].Ungated = true
		}
	}
	return ups
}

// ParseUpdates reads ArgvUpdates' listing (`ls -1p UpdatesDir`), newest id first.
func ParseUpdates(b []byte, booted string) []UpdateEntry {
	dirs, smoke := map[string]bool{}, map[string]bool{}
	for _, l := range lines(b) {
		l = strings.TrimSpace(l)
		if id, ok := strings.CutSuffix(l, "/"); ok && updateRe.MatchString(id) {
			dirs[id] = true
		} else if id, ok := strings.CutSuffix(l, ".smoke"); ok && updateRe.MatchString(id) {
			smoke[id] = true
		}
	}
	var out []UpdateEntry
	for id := range dirs {
		out = append(out, UpdateEntry{ID: id, Smoke: smoke[id], Booted: id == booted})
	}
	slices.SortFunc(out, func(a, b UpdateEntry) int { return cmp.Compare(b.ID, a.ID) })
	return out
}

// ListUpdates lists the staged versions, booted marking that one, and reads host.conf beside the
// listing for the update gate. The listing's failure, or Tower's being down, is the error.
func ListUpdates(ctx context.Context, r runner.Runner, booted string) ([]UpdateEntry, error) {
	outs, errs := runAll(ctx, r, [][]string{ArgvUpdates, ArgvHostConf})
	if err := firstTransport(errs); err != nil {
		return nil, err
	}
	if errs[0] != nil {
		return nil, errs[0]
	}
	return ungate(ParseUpdates(outs[0], booted), outs[1], errs[1]), nil
}

// ReadUpdates lists the staged versions, the booted one marked, reading the host line, the
// listing and host.conf (the update gate) in one round. A host line that fails or does not parse
// marks none booted (an install decides on a fresh read, which refuses an unknown booted version);
// the listing's failure, or Tower's being down, is the error.
func ReadUpdates(ctx context.Context, r runner.Runner) ([]UpdateEntry, error) {
	outs, errs := runAll(ctx, r, [][]string{ArgvHost, ArgvUpdates, ArgvHostConf})
	if err := firstTransport(errs); err != nil {
		return nil, err
	}
	if errs[1] != nil {
		return nil, errs[1]
	}
	booted := ""
	if errs[0] == nil {
		if h, err := ParseHost(outs[0]); err == nil {
			booted = h.TowerOSID
		}
	}
	return ungate(ParseUpdates(outs[1], booted), outs[2], errs[2]), nil
}
