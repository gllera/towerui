package tower

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// UpdatesDir is where the operator stages towerOS versions, one <id>/ directory each.
const UpdatesDir = "/mnt/hdd/backups/toweros"

// ArgvUpdates lists UpdatesDir. A towerOS without the directory (a fresh install, or one whose hdd
// pool is not imported) has nothing staged: the listing is empty, not a failure. A directory ls
// cannot read still fails.
var ArgvUpdates = []string{"sh", "-c", `[ ! -e "$1" ] || ls -1p "$1"`, "towerui-updates", UpdatesDir}

type UpdateEntry struct {
	ID     string
	Booted bool
}

// ParseUpdates reads ArgvUpdates' listing (`ls -1p UpdatesDir`), newest id first.
func ParseUpdates(b []byte, booted string) []UpdateEntry {
	var out []UpdateEntry
	for _, l := range lines(b) {
		if id, ok := strings.CutSuffix(strings.TrimSpace(l), "/"); ok && updateRe.MatchString(id) {
			out = append(out, UpdateEntry{ID: id, Booted: id == booted})
		}
	}
	slices.SortFunc(out, func(a, b UpdateEntry) int { return cmp.Compare(b.ID, a.ID) })
	return out
}

// ListUpdates lists the staged versions, booted marking that one. The listing's failure, or
// Tower's being down, is the error.
func ListUpdates(ctx context.Context, r runner.Runner, booted string) ([]UpdateEntry, error) {
	outs, errs := runAll(ctx, r, [][]string{ArgvUpdates})
	if errs[0] != nil {
		return nil, errs[0]
	}
	return ParseUpdates(outs[0], booted), nil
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
