package approve

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

const (
	// FreshFileLimit bounds a rules file a fresh load reads. It is the size of the largest candidate
	// cg_check takes.
	FreshFileLimit = 1 << 20

	// MaxFreshSandboxes bounds the sandbox definitions a fresh load compiles. Each one costs a
	// sandbox-exec, and no rules file has a use for more.
	MaxFreshSandboxes = 32
)

// NotEvaluatedError is a fresh load that stopped before it could say what a restart would do. A
// guard tripped: a file that is not a regular file, a file over its bound, a file whose aliases
// expand past their bound, more sandbox definitions than a call compiles, or a cancelled call. The load made no claim about a real restart.
type NotEvaluatedError struct {
	Path   string
	Reason string
}

func (e *NotEvaluatedError) Error() string {
	if e.Path == "" {
		return e.Reason
	}

	return e.Path + " " + e.Reason
}

// readGuarded reads a file a caller does not control, as a fresh load must. It opens without blocking,
// so a FIFO cannot hang the call, then checks the open handle is a regular file, so the check and the
// read are the same file. It reads at most limit bytes and reports a longer file as over its bound.
func readGuarded(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() {
		return nil, &NotEvaluatedError{Path: path, Reason: "is not a regular file, so it was not read"}
	}

	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}

	if int64(len(data)) > limit {
		return nil, &NotEvaluatedError{Path: path, Reason: fmt.Sprintf("is over the %d bytes a restart check reads, so it was not read", limit)}
	}

	return data, nil
}
