package runnertest

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/gllera/towerui/internal/runner"
)

// ReadCalls reads a file runner.WriteCalls wrote.
func ReadCalls(path string) ([]runner.Call, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var calls []runner.Call
	if err := json.Unmarshal(b, &calls); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return calls, nil
}

// Replay returns a Fake that answers each recorded argv as it was answered; anything else exits
// 127, as Fake does.
func Replay(calls []runner.Call) *Fake {
	f := &Fake{}
	for _, c := range calls {
		f.Set(c.Result(), c.Argv...)
	}
	return f
}
