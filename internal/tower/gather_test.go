package tower_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// towerMs is how long Tower takes to answer each status command, in milliseconds: the medians of
// five runs over the persistent SSH connection, measured on 2026-10-22. The mounts were not timed;
// they are one cat of a /proc file, as the host's.
func towerMs(argv []string) (float64, bool) {
	script := len(argv) > 3 && argv[0] == "sh" && argv[1] == "-c"
	switch {
	case slices.Equal(argv, tower.ArgvShareRecords):
		return 47.7, true
	case slices.Equal(argv, tower.ArgvZfsList):
		return 30.2, true
	case script && argv[3] == "towerui-probe":
		return 21.5, true
	case slices.Equal(argv, tower.ArgvVirshList):
		return 6.2, true
	case len(argv) == 3 && argv[0] == "virsh" && argv[1] == "dominfo":
		return 6.3, true
	case len(argv) == 4 && argv[0] == "virsh" && argv[1] == "dumpxml":
		return 7.0, true
	case slices.Equal(argv, tower.ArgvZpoolList), slices.Equal(argv, tower.ArgvZpoolStatus):
		return 3.0, true
	case slices.Equal(argv, tower.ArgvHost), slices.Equal(argv, tower.ArgvMounts):
		return 1.2, true
	case script && argv[3] == "towerui-folders":
		return 0.7, true
	}
	return 0, false
}

// timedFake is towertest's fake answering each status command after Tower's own time for it
// (towerMs), at most 8 at once, as the SSH runner opens no more sessions than that.
func timedFake(t *testing.T) *runner.Fake {
	f := towertest.NewFake()
	slots := make(chan struct{}, 8)
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		ms, ok := towerMs(argv)
		if !ok {
			t.Errorf("a status read ran %q, which has no timing", argv)
			return runner.Result{}, false, nil
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
		}
		defer func() { <-slots }()
		timer := time.NewTimer(time.Duration(ms * float64(time.Millisecond)))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
		}
		return runner.Result{}, false, nil // the fixtures answer
	}
	return f
}

// sortedCalls is f's calls in a fixed order, for comparing the commands of two reads.
func sortedCalls(f *runner.Fake) []string {
	var keys []string
	for _, c := range f.Calls() {
		keys = append(keys, runner.Key(c...))
	}
	slices.SortFunc(keys, cmp.Compare)
	return keys
}

// isVMCommand is a VM round's command: a VM's dominfo or dumpxml.
func isVMCommand(argv []string) bool {
	return len(argv) > 1 && argv[0] == "virsh" && (argv[1] == "dominfo" || argv[1] == "dumpxml")
}

// The VM round (dominfo and dumpxml for each VM) starts as soon as virsh list answers, beside the
// zfs reads and inside the same cap of 8: the first round's three slow reads (zfs get, zfs list
// and the probe) answer here only once every VM command has, and still the read ends, with the
// same commands and the same state as a read whose commands all answer at once. The held reads
// keep 3 of the 8 slots, so the VM round runs in the other 5, each VM command staying out a moment
// so that those of one turn overlap; a cap of its own would have all 8 out beside the 3, 11 at once.
//
// On Tower's timings (towerMs), for the fixtures' 4 VMs, the read is modelled at 55.4 ms with the
// rounds one after another (zfs get's 47.7, the folders round's 0.7, then the VM round's 8
// commands at once, 7.0) and at 48.4 ms with the VM round started at virsh list (6.2 ms; in the 5
// free slots it takes two turns and is done by 20.2 ms, while zfs get still runs). The test logs a
// read on those timings beside the two, for comparison only.
func TestGatherStartsTheVMRoundAtVirshList(t *testing.T) {
	f := towertest.NewFake()
	vmCommands := 2 * len(tower.ParseVirshList([]byte(towertest.VirshListOut)))
	slow := [][]string{tower.ArgvShareRecords, tower.ArgvZfsList, tower.ArgvShareProbe(tower.DefaultSMBFile, tower.DefaultNFSFile)}
	vmRound := make(chan struct{}) // closed once every VM command has answered
	var once sync.Once
	open := func() { once.Do(func() { close(vmRound) }) }
	fallback := time.AfterFunc(10*time.Second, func() {
		t.Error("the VM round waited for the first round: its slow reads were let go after 10 s")
		open()
	})
	defer fallback.Stop()
	allOut := make(chan struct{}) // closed once every VM command is out at once
	var allOutOnce sync.Once
	var mu sync.Mutex
	var asked, peak, vmOut, answered int
	f.Func = func(_ context.Context, argv []string) (runner.Result, bool, error) {
		vm := isVMCommand(argv)
		mu.Lock()
		asked++
		peak = max(peak, asked)
		if vm {
			if vmOut++; vmOut == vmCommands {
				allOutOnce.Do(func() { close(allOut) })
			}
		}
		mu.Unlock()
		switch {
		case slices.ContainsFunc(slow, func(s []string) bool { return slices.Equal(s, argv) }):
			<-vmRound
		case vm:
			// out until every VM command is, which only a cap of the VM round's own would allow,
			// or for a moment, so that the commands of one turn overlap
			select {
			case <-allOut:
			case <-time.After(100 * time.Millisecond):
			}
		}
		mu.Lock()
		defer mu.Unlock()
		asked--
		if vm {
			vmOut--
			if answered++; answered == vmCommands {
				open()
			}
		}
		return runner.Result{}, false, nil // the fixtures answer
	}
	st, err := tower.Gather(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	ref := towertest.NewFake()
	want := gather(t, ref)
	if got, wantCalls := sortedCalls(f), sortedCalls(ref); !slices.Equal(got, wantCalls) {
		t.Errorf("commands %q, want %q", got, wantCalls)
	}
	if !reflect.DeepEqual(st, want) {
		t.Errorf("state %+v, want %+v", st, want)
	}
	if peak > 8 {
		t.Errorf("the read had %d commands out at once, past its cap of 8", peak)
	}

	const sequentialMs, overlappedMs = 47.7 + 0.7 + 7.0, 47.7 + 0.7
	start := time.Now()
	if _, err := tower.Gather(context.Background(), timedFake(t)); err != nil {
		t.Fatal(err)
	}
	ms := func(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
	t.Logf("on Tower's timings a full read took %v; modelled %v with the rounds one after another, %v with the VM round at virsh list",
		time.Since(start).Round(100*time.Microsecond), ms(sequentialMs), ms(overlappedMs))
}

// A transport failure in the first round fails the read with that error and cancels the VM round
// virsh list has started: a VM command out on Tower ends at once instead of at its own deadline,
// and one still waiting for a slot reaches the runner with its ctx ended, where the SSH runner
// returns before it would dial the link again.
//
// virsh list answers once zpool list has reached the runner, holding its slot, so that the VM
// commands held out never take every slot from it; zpool list then drops the link once a VM
// command is out.
func TestGatherFirstRoundTransportFailureCancelsTheVMRound(t *testing.T) {
	f := towertest.NewFake()
	lost := fmt.Errorf("%w: connection lost", runner.ErrTransport)
	zpoolIn := make(chan struct{}) // closed as zpool list reaches the runner
	held := make(chan struct{})    // closed as the first VM command is held out
	var once sync.Once
	var mu sync.Mutex
	var cancelled, late int
	f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
		switch {
		case slices.Equal(argv, tower.ArgvZpoolList):
			close(zpoolIn)
			select {
			case <-held:
			case <-ctx.Done():
				t.Error("the VM round never started beside the first round")
			}
			return runner.Result{}, true, lost
		case slices.Equal(argv, tower.ArgvVirshList):
			<-zpoolIn
		case isVMCommand(argv):
			mu.Lock()
			if ctx.Err() != nil {
				late++
				mu.Unlock()
				return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
			}
			mu.Unlock()
			once.Do(func() { close(held) })
			<-ctx.Done()
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(ctx.Err(), context.Canceled) {
				cancelled++
			} else {
				t.Errorf("%q ran on to its own deadline after the first round failed at the link", argv)
			}
			return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
		}
		return runner.Result{}, false, nil // the fixtures answer
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := tower.Gather(ctx, f); !errors.Is(err, lost) {
		t.Fatalf("got %v, want the first round's %v", err, lost)
	}
	if cancelled+late == 0 {
		t.Error("no VM command was cancelled, out or waiting for a slot")
	}
	t.Logf("%d VM commands cancelled while out, %d reached the runner cancelled", cancelled, late)
}

// A first-round failure that is not the link's (zpool list exiting 1, or running out its own
// deadline: a TimeoutError) fails only its section and cancels nothing. The VM round starts here
// once zpool list has failed, and each VM command waits a moment for a cancel on its way, so that
// a read cancelling the VM round on any error would fail.
func TestGatherFirstRoundCommandFailureLeavesTheVMRound(t *testing.T) {
	for _, c := range []struct {
		name   string
		budget time.Duration // the read's; 0 for none
		zpool  func(context.Context) (runner.Result, error)
		want   string // in Errors["pools"]
	}{
		{"exit 1", 0, func(context.Context) (runner.Result, error) {
			return runner.Result{Exit: 1, Stderr: []byte("cannot open pools")}, nil
		}, "zpool list -Hp: exit 1: cannot open pools"},
		{"timeout", 500 * time.Millisecond, func(ctx context.Context) (runner.Result, error) {
			<-ctx.Done()
			return runner.Result{}, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
		}, "zpool list -Hp timed out after "},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := towertest.NewFake()
			failed := make(chan struct{}) // closed as zpool list answers
			var mu sync.Mutex
			var cancelled int
			f.Func = func(ctx context.Context, argv []string) (runner.Result, bool, error) {
				switch {
				case slices.Equal(argv, tower.ArgvZpoolList):
					res, err := c.zpool(ctx)
					close(failed)
					return res, true, err
				case slices.Equal(argv, tower.ArgvVirshList):
					<-failed
				case isVMCommand(argv):
					select {
					case <-ctx.Done():
					case <-time.After(20 * time.Millisecond):
					}
					if errors.Is(ctx.Err(), context.Canceled) {
						mu.Lock()
						cancelled++
						mu.Unlock()
						return runner.Result{}, true, fmt.Errorf("%w: %v", runner.ErrTransport, ctx.Err())
					}
				}
				return runner.Result{}, false, nil // the fixtures answer
			}
			ctx := context.Background()
			if c.budget > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, c.budget)
				defer cancel()
			}
			st, err := tower.Gather(ctx, f)
			if cancelled > 0 {
				t.Errorf("%d VM commands found their ctx cancelled", cancelled)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Errors["pools"]; !strings.HasPrefix(got, c.want) || len(st.Errors) != 1 {
				t.Errorf("errors %v, want only pools: %q...", st.Errors, c.want)
			}
			if len(st.VMs) != 4 || st.VM("puck.v2").MemoryKiB != 31457280 {
				t.Errorf("VMs: %+v", st.VMs)
			}
		})
	}
}

// A transport failure in the VM round fails the read, as one in the first round does, though that
// round has its own answers by then.
func TestGatherVMRoundTransportFailure(t *testing.T) {
	f := towertest.NewFake()
	f.SetErr(fmt.Errorf("%w: connection lost", runner.ErrTransport), tower.ArgvDumpXML("gateway")...)
	if _, err := tower.Gather(context.Background(), f); !errors.Is(err, runner.ErrTransport) {
		t.Fatalf("got %v, want ErrTransport", err)
	}
}
