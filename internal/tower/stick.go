package tower

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gllera/towerui/internal/runner"
)

// ArgvStick is towerOS's own report of its boot stick: a switch waiting to be confirmed, the versions
// that can boot, newest first, and the stick's settings against the live ones. It takes no lock. It is
// asked only when it can answer: tower-config logs each refusal to the kernel's log, and a page that
// refreshes itself would fill that while the stick is gone.
var ArgvStick = argvStickAt("/media/stick")

func argvStickAt(dir string) []string {
	return []string{"sh", "-c", `mountpoint -q "$1" || { echo "the boot stick is not mounted" >&2; exit 2; }
[ -d "$1/site" ] || { echo "this boot stick predates generations, so it has no list of versions" >&2; exit 2; }
exec tower-config status`, "towerui-stick", dir}
}

// The states of a version on the stick, as tower-config prints them.
const (
	GenBlessed = "blessed" // it passed its checks: the stick keeps it
	GenTrial   = "trial"   // it has tries left, one of them maybe running
	GenBad     = "bad"     // it has none: it failed its checks, or it runs on its last try
)

// Generation is a version on the boot stick: a towerOS base with this host's settings.
type Generation struct {
	ID      string // what boots; the base's own id until its settings change
	Base    string // the towerOS version it is built on
	State   string // GenBlessed, GenTrial or GenBad
	Running bool   // Tower booted it
}

// OnTrial is true for a version that towerOS has not kept: one with tries left, or the running one on
// its last try.
func (g *Generation) OnTrial() bool {
	return g.State == GenTrial || g.State == GenBad && g.Running
}

// Stick is what the boot stick holds. The zero Stick is one that was not read: no rule takes it.
type Stick struct {
	Generations []Generation // newest first, the order in which the stick boots them (a bad one last)
	Switch      string       // tower-config's line on a live switch that is not kept yet, "" for none
}

// Running is the version Tower booted, nil when the stick does not hold it.
func (s *Stick) Running() *Generation {
	return find(s.Generations, func(g *Generation) bool { return g.Running })
}

// Trial is the version on trial, running or waiting for a restart, or nil.
func (s *Stick) Trial() *Generation {
	return find(s.Generations, (*Generation).OnTrial)
}

// Proven is the newest version that passed its checks, the one towerOS itself falls back to, or nil. A
// version that the stick also holds as a trial (a power cut while bless renamed it) is not: which of
// its two entries the boot loader takes is not known.
func (s *Stick) Proven() *Generation {
	return find(s.Generations, func(g *Generation) bool {
		return g.State == GenBlessed && find(s.Generations, func(o *Generation) bool { return o.ID == g.ID && o.State != GenBlessed }) == nil
	})
}

// Next is the version a plain restart boots: the newest that has not failed. nil when all have.
func (s *Stick) Next() *Generation {
	return find(s.Generations, func(g *Generation) bool { return g.State != GenBad })
}

// HasBase is true when a version on the stick is built on base.
func (s *Stick) HasBase(base string) bool {
	return find(s.Generations, func(g *Generation) bool { return g.Base == base }) != nil
}

// ParseStick reads ArgvStick's report: "ID base BASE STATE", then " running" and " live" (the settings
// in use are a kept switch's), and a first line for a live switch, whose state ends in "switch, live:".
// A line that is neither is an error, since no version may be left out unsaid.
func ParseStick(b []byte) (Stick, error) {
	var s Stick
	for _, l := range lines(b) {
		if strings.HasPrefix(l, "site: ") || strings.TrimSpace(l) == "" {
			continue
		}
		f := strings.Fields(l)
		if len(f) < 4 || f[1] != "base" || ValidUpdateID(f[0]) != nil {
			return Stick{}, fmt.Errorf("tower-config status: unexpected line %q", l)
		}
		if len(f) > 5 && f[4] == "switch," && f[5] == "live:" {
			s.Switch = l
			continue
		}
		g := Generation{ID: f[0], Base: f[2], State: f[3]}
		if ValidUpdateID(g.Base) != nil || g.State != GenBlessed && g.State != GenTrial && g.State != GenBad {
			return Stick{}, fmt.Errorf("tower-config status: unexpected line %q", l)
		}
		for _, w := range f[4:] {
			switch w {
			case "running":
				g.Running = true
			case "live":
			default:
				return Stick{}, fmt.Errorf("tower-config status: unexpected line %q", l)
			}
		}
		s.Generations = append(s.Generations, g)
	}
	if len(s.Generations) == 0 {
		return Stick{}, errors.New("tower-config status names no version")
	}
	return s, nil
}

// ReadStick reads the boot stick. A towerOS without tower-config, a stick it cannot read and a report
// towerui cannot read are errors; so is Tower's being down (runner.ErrTransport).
func ReadStick(ctx context.Context, r runner.Runner) (Stick, error) {
	outs, errs := runAll(ctx, r, [][]string{ArgvStick})
	if errs[0] != nil {
		return Stick{}, errs[0]
	}
	return ParseStick(outs[0])
}

// ArgvBootBase makes a version on base, one that is on the stick, with today's settings, the next
// boot's trial. It never restarts Tower.
func ArgvBootBase(base string) []string { return []string{"tower-config", "boot", "--base", base} }

// CompareVersions orders two towerOS ids (toweros-YYYYMMDD.N) by date, then by N as a number.
func CompareVersions(a, b string) int {
	ad, an, _ := strings.Cut(a, ".")
	bd, bn, _ := strings.Cut(b, ".")
	an, bn = strings.TrimLeft(an, "0"), strings.TrimLeft(bn, "0")
	return cmp.Or(cmp.Compare(ad, bd), cmp.Compare(len(an), len(bn)), cmp.Compare(an, bn))
}
