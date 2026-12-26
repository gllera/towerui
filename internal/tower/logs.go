package tower

import (
	"context"
	"fmt"
	"strconv"

	"github.com/gllera/towerui/internal/runner"
)

type LogSource string

const (
	LogMessages    LogSource = "messages"     // the system log without cron's own lines
	LogMessagesAll LogSource = "messages-all" // every line of it
	LogQemu        LogSource = "qemu"
	LogZpoolEvents LogSource = "zpool-events"
	LogBoots       LogSource = "boots"
	LogBless       LogSource = "bless"
	LogStickCheck  LogSource = "stick-check"
)

// LogLines clamps a requested line count: 200 when unset, at most 1000.
func LogLines(n int) int {
	if n < 1 {
		return 200
	}
	if n > 1000 {
		return 1000
	}
	return n
}

// messagesScript is the last $1 lines of the file $2 but for those cron writes each time it runs a
// job: with a job every minute they are nearly the whole system log. A job cron could not run is
// logged at another level, and stays. A file that cannot be read is tail's to report.
const messagesScript = `[ -r "$2" ] || exec tail -n "$1" "$2"
grep -v ' cron\.info crond\[' "$2" | tail -n "$1"
`

const messagesPath = "/var/log/messages"

// ArgvLog tails one fixed log source; n is clamped by LogLines.
func ArgvLog(src LogSource, vm string, n int) ([]string, error) {
	ns := strconv.Itoa(LogLines(n))
	tail := func(path string) []string { return []string{"tail", "-n", ns, path} }
	switch src {
	case LogMessages:
		return []string{"sh", "-c", messagesScript, "towerui-messages", ns, messagesPath}, nil
	case LogMessagesAll:
		return tail(messagesPath), nil
	case LogQemu:
		if err := ValidVM(vm); err != nil {
			return nil, err
		}
		return tail("/var/log/libvirt/qemu/" + vm + ".log"), nil
	case LogZpoolEvents:
		return []string{"sh", "-c", `zpool events -H | tail -n "$1"`, "sh", ns}, nil
	case LogBoots:
		return tail("/var/log/toweros/boots"), nil
	case LogBless:
		return tail("/var/log/toweros/bless.log"), nil
	case LogStickCheck:
		return tail("/var/log/toweros/stick-check"), nil
	}
	return nil, fmt.Errorf("unknown log source %q", src)
}

// VMNames lists the VMs that Tower defines.
func VMNames(ctx context.Context, r runner.Runner) ([]string, error) {
	out, err := read(ctx, r, ArgvVirshList...)
	if err != nil {
		return nil, err
	}
	return ParseVirshList(out), nil
}

// ReadLog tails one log source (ArgvLog): its text, or why it could not be read.
func ReadLog(ctx context.Context, r runner.Runner, src LogSource, vm string, n int) (string, error) {
	argv, err := ArgvLog(src, vm, n)
	if err != nil {
		return "", err
	}
	out, err := read(ctx, r, argv...)
	return string(out), err
}
