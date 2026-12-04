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

type UpdateEntry struct {
	ID     string
	Smoke  bool // <id>.smoke exists (tower-update still checks its hash)
	Booted bool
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

func ListUpdates(ctx context.Context, r runner.Runner, booted string) ([]UpdateEntry, error) {
	out, err := read(ctx, r, ArgvUpdates...)
	if err != nil {
		return nil, err
	}
	return ParseUpdates(out, booted), nil
}

// ReadUpdates lists the staged versions, the booted one marked, reading the host line and the
// listing in one round. A host line that fails or does not parse marks none booted (an install
// decides on a fresh read, which refuses an unknown booted version); the listing's failure, or
// Tower's being down, is the error.
func ReadUpdates(ctx context.Context, r runner.Runner) ([]UpdateEntry, error) {
	outs, errs := runAll(ctx, r, [][]string{ArgvHost, ArgvUpdates})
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
	return ParseUpdates(outs[1], booted), nil
}
