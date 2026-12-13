package tower_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/gllera/towerui/internal/tower"
	"github.com/gllera/towerui/internal/towertest"
)

// TestRealCaptureGathers reads the whole state from Tower's real output: calls.json, recorded with
// towerui's own argv by scripts/capture-real.sh.
func TestRealCaptureGathers(t *testing.T) {
	f := towertest.ReplayReal(t, filepath.Join("testdata", "real", "calls.json"))
	st, err := tower.GatherWith(context.Background(), f, tower.DefaultSharePaths, tower.All)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Errors) != 0 {
		t.Fatalf("sections failed on Tower's real output: %v", st.Errors)
	}
	if len(st.VMs) == 0 || len(st.Pools) == 0 || len(st.Datasets) == 0 || len(st.Shares.Accounts) == 0 || len(st.Shares.Records) == 0 {
		t.Fatalf("empty: %d VMs, %d pools, %d datasets, %d accounts, %d share records",
			len(st.VMs), len(st.Pools), len(st.Datasets), len(st.Shares.Accounts), len(st.Shares.Records))
	}
}
