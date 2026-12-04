package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sync"
	"unicode/utf8"
)

// Call is one recorded run, as calls.json holds it: the argv and what came back. Output that is
// not UTF-8 goes in Stdout64/Stderr64 (base64) instead, so that every byte is kept and the rest
// reads as text.
type Call struct {
	Argv     []string `json:"argv"`
	Exit     int      `json:"exit"`
	Stdout   string   `json:"stdout"`
	Stderr   string   `json:"stderr,omitempty"`
	Stdout64 []byte   `json:"stdout64,omitempty"`
	Stderr64 []byte   `json:"stderr64,omitempty"`
}

// Result is the recorded run as a Runner returns it.
func (c Call) Result() Result {
	res := Result{Stdout: []byte(c.Stdout), Stderr: []byte(c.Stderr), Exit: c.Exit}
	if c.Stdout64 != nil {
		res.Stdout = c.Stdout64
	}
	if c.Stderr64 != nil {
		res.Stderr = c.Stderr64
	}
	return res
}

// text splits output into the string Call keeps when it is UTF-8 and the bytes it keeps otherwise.
func text(b []byte) (string, []byte) {
	if utf8.Valid(b) {
		return string(b), nil
	}
	return "", append([]byte(nil), b...)
}

// Recorder passes every run on to R and keeps what came back: how scripts/capture-real.sh
// records Tower's real output with towerui's own argv, for the replay tests (Replay).
type Recorder struct {
	R Runner

	mu    sync.Mutex
	calls []Call
}

// Run runs argv on R. A transport failure is passed on and not kept: nothing came back to replay.
func (r *Recorder) Run(ctx context.Context, argv []string, stdin []byte) (Result, error) {
	res, err := r.R.Run(ctx, argv, stdin)
	if err != nil {
		return res, err
	}
	c := Call{Argv: append([]string(nil), argv...), Exit: res.Exit}
	c.Stdout, c.Stdout64 = text(res.Stdout)
	c.Stderr, c.Stderr64 = text(res.Stderr)
	r.mu.Lock()
	r.calls = append(r.calls, c)
	r.mu.Unlock()
	return res, nil
}

// Calls returns what was recorded, sorted by argv, so that two captures of the same Tower differ
// only where its output did (the status reads run concurrently and finish in any order).
func (r *Recorder) Calls() []Call {
	r.mu.Lock()
	calls := slices.Clone(r.calls)
	r.mu.Unlock()
	slices.SortStableFunc(calls, func(a, b Call) int { return slices.Compare(a.Argv, b.Argv) })
	return calls
}

// WriteCalls writes calls to path as indented JSON, with < > & left as they are so that XML reads.
func WriteCalls(path string, calls []Call) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(calls); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

// ReadCalls reads a file WriteCalls wrote.
func ReadCalls(path string) ([]Call, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var calls []Call
	if err := json.Unmarshal(b, &calls); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return calls, nil
}

// Replay returns a Fake that answers each recorded argv as it was answered; anything else exits
// 127, as Fake does.
func Replay(calls []Call) *Fake {
	f := &Fake{}
	for _, c := range calls {
		f.Set(c.Result(), c.Argv...)
	}
	return f
}
