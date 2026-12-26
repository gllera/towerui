package web

import (
	"fmt"
	"sync"
	"time"

	"github.com/gllera/towerui/internal/tower"
)

const (
	// stopPatience is how long a VM asked to shut down shows as on its way down: as long as
	// towerOS gives its VMs when Tower itself goes down.
	stopPatience = 3 * time.Minute
	// stopForget is when a request that came to nothing (a guest that ignored it, a restart that
	// never came) is no longer shown.
	stopForget = 15 * time.Minute
	// bootSettle is how long after a boot a VM that starts with Tower is waited for; for bootWatch
	// the overview refreshes itself whatever runs, since a VM's one-time mark is gone once libvirt has
	// tried to start it.
	bootSettle = 5 * time.Minute
	bootWatch  = 3 * time.Minute
)

// progress is what this towerui asked Tower for that Tower's state does not show yet: libvirt says
// a VM is running until its guest has gone off, and after a restart Tower answers for as long as
// its VMs take to shut down. It lives in memory alone: without it (a towerui started since) the
// pages show the state as it is.
type progress struct {
	mu       sync.Mutex
	stopping map[string]time.Time // the VMs asked to shut down, and when
	off      map[string]time.Time // the VMs turned off from here and not started from here since, and when
	power    *powerDown           // the restart or power off Tower took, or nil
	trial    time.Time            // when the boot stick last showed a version on trial that runs, zero when it showed none
}

type powerDown struct {
	Action string // "restart" or "poweroff"
	At     time.Time
	Boot   string   // the version the restart boots once, in place of the one on trial; "" for none
	Starts []string // the VMs the boot after a restart starts
}

// asked notes that Tower took a VM's shutdown.
func (p *progress) asked(vm string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopping == nil {
		p.stopping = map[string]time.Time{}
	}
	p.stopping[vm] = now
	p.turnedOff(vm, now)
}

// turnedOff notes that a VM is off by the user's wish; p.mu is held.
func (p *progress) turnedOff(vm string, now time.Time) {
	if p.off == nil {
		p.off = map[string]time.Time{}
	}
	p.off[vm] = now
}

// started forgets a VM's shutdown: it was started since.
func (p *progress) started(vm string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.stopping, vm)
	delete(p.off, vm)
}

// cut forgets a VM's shutdown, as its power was cut.
func (p *progress) cut(vm string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.stopping, vm)
	p.turnedOff(vm, now)
}

// offSince says whether a VM was turned off from here after t.
func (p *progress) offSince(vm string, t time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.off[vm].After(t)
}

// waiting says whether a VM asked to shut down less than stopPatience ago is not known to be off,
// even when Tower did not answer just now.
func (p *progress) waiting(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, at := range p.stopping {
		if now.Sub(at) < stopPatience {
			return true
		}
	}
	return false
}

// sawTrial notes whether the boot stick, just read, shows a version on trial that runs and that
// towerOS is still checking.
func (p *progress) sawTrial(running bool, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.trial = (time.Time{}); running {
		p.trial = now
	}
}

// onTrial says whether the last look at the boot stick showed such a trial, and that was not so long
// ago that it must be over: a read that fails meanwhile does not end the wait.
func (p *progress) onTrial(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.trial.IsZero() && now.Sub(p.trial) < blessLate
}

// stops is how long ago each VM still on its way down was asked to shut down. It forgets one that
// st shows shut off or gone, one asked stopForget ago, and one asked before Tower booted; one that st
// could not read is kept.
func (p *progress) stops(st *tower.State, now time.Time) map[string]time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]time.Duration{}
	up, booted := upFor(st)
	for name, at := range p.stopping {
		vm := st.VM(name)
		_, unread := st.Errors["vms"]
		switch {
		case now.Sub(at) >= stopForget, booted && up < now.Sub(at), vm == nil && !unread, vm != nil && !vm.Active():
			delete(p.stopping, name)
		case vm != nil:
			out[name] = now.Sub(at)
		}
	}
	return out
}

// going notes the restart or power off that Tower took. It takes every VM down, so what one was asked
// alone is over.
func (p *progress) going(d powerDown) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.power = &d
	clear(p.stopping)
}

// tower is the restart or power off Tower is still busy with, or nil. It is over when st shows
// Tower up for less time than has passed since (it has booted), or stopForget after it. st is nil
// when Tower does not answer.
func (p *progress) tower(st *tower.State, now time.Time) *powerDown {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.power == nil {
		return nil
	}
	ago := now.Sub(p.power.At)
	if up, ok := upFor(st); ago >= stopForget || ok && up < ago {
		p.power = nil
	}
	return p.power
}

// fmtAgo is a short while in words: "1 s" at least, "20 s", then "3 min".
func fmtAgo(d time.Duration) string {
	if d < 2*time.Minute {
		return fmt.Sprintf("%d s", max(1, int(d.Seconds())))
	}
	return fmt.Sprintf("%d min", int(d.Minutes()))
}

// goingText says that Tower is on its way down, "" when it is not.
func (s *Server) goingText(st *tower.State) string {
	now := s.opt.Now()
	d := s.progress.tower(st, now)
	if d == nil {
		return ""
	}
	since := ""
	if ago := now.Sub(d.At); ago >= time.Second {
		since = ", " + fmtAgo(ago)
	}
	if d.Action == "poweroff" {
		return "Tower is powering off" + since + ". Its VMs shut down first, up to 3 minutes; then it stays off until its power button is pressed."
	}
	starts := ""
	if len(d.Starts) > 0 {
		starts = " and starts " + tower.AndList(d.Starts)
	}
	return "Tower is restarting" + since + ". Its VMs shut down first, up to 3 minutes; then it boots" + cond(d.Boot != "", " "+d.Boot, "") + starts + "."
}

// upFor is how long Tower has been up; ok is false when that could not be read.
func upFor(st *tower.State) (up time.Duration, ok bool) {
	if st == nil || !st.HasRead("host") || st.Errors["host"] != "" {
		return 0, false
	}
	return st.Host.Uptime, true
}

// bootingText says, just after a boot, which of the VMs that start with Tower, or were marked to
// start once, are still off; "" when all of them run, or Tower has been up for a while. One that was
// turned off from here since the boot is off on purpose.
func (s *Server) bootingText(st *tower.State) string {
	up, ok := upFor(st)
	if !ok || up >= bootSettle {
		return ""
	}
	var off []string
	for _, vm := range st.VMs {
		if (vm.Autostart || vm.Once) && !vm.Active() && !s.progress.offSince(vm.Name, s.opt.Now().Add(-up)) {
			off = append(off, vm.Name)
		}
	}
	if len(off) == 0 {
		return ""
	}
	return fmt.Sprintf("Tower started %s ago; %s, which %s with it, %s still off.", fmtAgo(up), tower.AndList(off),
		cond(len(off) == 1, "starts", "start"), cond(len(off) == 1, "is", "are"))
}
