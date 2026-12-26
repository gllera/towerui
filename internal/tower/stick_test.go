package tower

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gllera/towerui/internal/runner"
	"github.com/gllera/towerui/internal/runner/runnertest"
)

const (
	stickProven = "toweros-20261217.1 base toweros-20261217.1 blessed running\n" +
		"toweros-20261214.2 base toweros-20261214.2 blessed\n" +
		"site: as live\n"
	stickTrial = "toweros-20261220.1 base toweros-20261214.2 trial running\n" +
		"toweros-20261217.1 base toweros-20261217.1 blessed\n" +
		"site: as live\n"
)

func TestParseStick(t *testing.T) {
	for name, c := range map[string]struct {
		in   string
		want Stick
	}{
		"all proven": {stickProven, Stick{Generations: []Generation{
			{ID: "toweros-20261217.1", Base: "toweros-20261217.1", State: GenBlessed, Running: true},
			{ID: "toweros-20261214.2", Base: "toweros-20261214.2", State: GenBlessed}}}},
		"a trial of older settings": {stickTrial, Stick{Generations: []Generation{
			{ID: "toweros-20261220.1", Base: "toweros-20261214.2", State: GenTrial, Running: true},
			{ID: "toweros-20261217.1", Base: "toweros-20261217.1", State: GenBlessed}}}},
		"a kept switch, live": {"toweros-20261220.1 base toweros-20261217.1 trial live\ntoweros-20261217.1 base toweros-20261217.1 blessed running\nsite: changed since toweros-20261220.1\n",
			Stick{Generations: []Generation{
				{ID: "toweros-20261220.1", Base: "toweros-20261217.1", State: GenTrial},
				{ID: "toweros-20261217.1", Base: "toweros-20261217.1", State: GenBlessed, Running: true}}}},
		"a switch to confirm": {"toweros-20261220.1 base toweros-20261217.1 pending switch, live: confirm by 12:02:00, or the host reboots into toweros-20261217.1\n" +
			"toweros-20261217.1 base toweros-20261217.1 blessed running\nsite: as live\n",
			Stick{Switch: "toweros-20261220.1 base toweros-20261217.1 pending switch, live: confirm by 12:02:00, or the host reboots into toweros-20261217.1",
				Generations: []Generation{{ID: "toweros-20261217.1", Base: "toweros-20261217.1", State: GenBlessed, Running: true}}}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseStick([]byte(c.in))
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

// A report towerui does not know in full is no report: a rule must not take a stick with a line missing.
func TestParseStickRefuses(t *testing.T) {
	for _, in := range []string{
		"", "site: as live\n",
		"toweros-20261217.1 base toweros-20261217.1\n",
		"toweros-20261217.1 base toweros-20261217.1 resting\n",
		"toweros-20261217.1 base toweros-20261217.1 blessed running twice\n",
		"toweros-20261217.1 base ../etc blessed\n",
		"generation 7 base toweros-20261217.1 blessed\n",
		stickProven + "surprise\n",
	} {
		if s, err := ParseStick([]byte(in)); err == nil || len(s.Generations) > 0 {
			t.Errorf("%q: %+v, %v", in, s, err)
		}
	}
}

func TestStickVersions(t *testing.T) {
	id := func(g *Generation) string {
		if g == nil {
			return ""
		}
		return g.ID
	}
	gens := func(states ...string) Stick {
		var s Stick
		for i, st := range states {
			state, running := strings.CutSuffix(st, "*")
			v := string(rune('9' - i))
			s.Generations = append(s.Generations, Generation{ID: v, Base: v, State: state, Running: running})
		}
		return s
	}
	for name, c := range map[string]struct {
		stick                        Stick
		running, trial, proven, next string
	}{
		"all proven":               {gens("blessed*", "blessed"), "9", "", "9", "9"},
		"the trial runs":           {gens("trial*", "blessed"), "9", "9", "8", "9"},
		"on its last try":          {gens("bad*", "blessed"), "9", "9", "8", "8"},
		"the trial waits":          {gens("trial", "blessed*"), "8", "9", "8", "9"},
		"it failed":                {gens("bad", "blessed*"), "8", "", "8", "8"},
		"went back to an older":    {gens("blessed", "blessed*"), "8", "", "9", "9"},
		"nothing proven, no entry": {gens("bad"), "", "", "", ""},
		"not read":                 {Stick{}, "", "", "", ""},
		"two entries for the trial (a power cut while bless kept it)": {
			Stick{Generations: []Generation{{ID: "9", State: GenBlessed, Running: true}, {ID: "9", State: GenTrial, Running: true}, {ID: "8", State: GenBlessed}}}, "9", "9", "8", "9"},
	} {
		t.Run(name, func(t *testing.T) {
			s := c.stick
			if got := []string{id(s.Running()), id(s.Trial()), id(s.Proven()), id(s.Next())}; !slices.Equal(got, []string{c.running, c.trial, c.proven, c.next}) {
				t.Errorf("running, trial, proven, next: %q", got)
			}
		})
	}
	s, _ := ParseStick([]byte(stickTrial))
	if !s.HasBase("toweros-20261214.2") || s.HasBase("toweros-20261220.1") {
		t.Error("a base is what a version is built on, not its id")
	}
}

func TestReadStick(t *testing.T) {
	f := &runnertest.Fake{}
	f.Set(runner.Result{Stdout: []byte(stickProven)}, ArgvStick...)
	if s, err := ReadStick(context.Background(), f); err != nil || len(s.Generations) != 2 {
		t.Errorf("%+v, %v", s, err)
	}
	f.Set(runner.Result{Exit: 127, Stderr: []byte("sh: tower-config: not found")}, ArgvStick...)
	if s, err := ReadStick(context.Background(), f); err == nil || errors.Is(err, runner.ErrTransport) || len(s.Generations) > 0 {
		t.Errorf("a towerOS without tower-config: %+v, %v", s, err)
	}
}

func TestCompareVersions(t *testing.T) {
	want := []string{"toweros-20261213.1", "toweros-20261214.2", "toweros-20261214.10", "toweros-20261217.1"}
	got := []string{want[3], want[2], want[0], want[1]}
	slices.SortFunc(got, CompareVersions)
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if CompareVersions("toweros-20261214.2", "toweros-20261214.02") != 0 {
		t.Error("a leading zero is no newer version")
	}
}

// tower-config is asked only when the stick is there: it logs every refusal to the kernel's log.
func TestArgvStickAsksOnlyWhenItCan(t *testing.T) {
	bin, stick := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{"tower-config": `echo "asked $*"`, "mountpoint": `[ -e "$2/mounted" ]`} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	run := func() (string, int) {
		res, err := runner.Local{}.Run(context.Background(), argvStickAt(stick), nil)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(res.Stdout) + string(res.Stderr)), res.Exit
	}
	if out, rc := run(); rc != 2 || out != "the boot stick is not mounted" {
		t.Errorf("not mounted: %q, %d", out, rc)
	}
	if err := os.WriteFile(filepath.Join(stick, "mounted"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, rc := run(); rc != 2 || !strings.Contains(out, "predates generations") {
		t.Errorf("no site: %q, %d", out, rc)
	}
	if err := os.Mkdir(filepath.Join(stick, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, rc := run(); rc != 0 || out != "asked status" {
		t.Errorf("there: %q, %d", out, rc)
	}
}
