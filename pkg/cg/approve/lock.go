package approve

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// DefaultLockTimeout bounds the wait for another process to finish writing a rules file.
const DefaultLockTimeout = 5 * time.Second

// lockPollInterval is how often a blocked writer retries the lock.
const lockPollInterval = 10 * time.Millisecond

// ErrLockTimeout reports that another process held the rules file's directory lock for the whole
// wait. The write was not made.
var ErrLockTimeout = errors.New("timed out waiting for another cg process to finish writing the rules file")

// dirLock takes an advisory flock on the directory that holds a rules file.
//
// The lock cannot sit on the file, because the atomic rename replaces its inode. A lock on the
// directory leaves no sidecar file to ignore. The wait is bounded, because a gated command can take
// the same lock, and an unbounded wait would hang the server's remember path.
//
// Zero fields take the defaults. Tests inject Now and Sleep so a timeout needs no real wait.
type dirLock struct {
	Timeout time.Duration
	Poll    time.Duration
	Now     func() time.Time
	Sleep   func(time.Duration)
}

// acquire takes the lock on dir and returns the function that releases it. A directory that does
// not exist is created when create is set. Otherwise nothing can be writing there, so acquire
// returns a release that does nothing.
func (l dirLock) acquire(dir string, create bool) (func(), error) {
	if create {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("creating %s: %w", dir, err)
		}
	}

	f, err := os.Open(dir)
	if err != nil {
		if os.IsNotExist(err) && !create {
			return func() {}, nil
		}
		return nil, fmt.Errorf("opening %s for locking: %w", dir, err)
	}

	timeout, poll, now, sleep := l.Timeout, l.Poll, l.Now, l.Sleep
	if timeout <= 0 {
		timeout = DefaultLockTimeout
	}
	if poll <= 0 {
		poll = lockPollInterval
	}
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = time.Sleep
	}

	deadline := now().Add(timeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}

		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK):
			if !now().Before(deadline) {
				f.Close()
				return nil, fmt.Errorf("%w: %s", ErrLockTimeout, dir)
			}
			sleep(poll)
		default:
			f.Close()
			return nil, fmt.Errorf("locking %s: %w", dir, err)
		}
	}
}

// lockRules takes the lock for the rules file at real, a path already resolved past any symlink.
// The lock sits on the directory of the file the link names, so every process that reaches the file
// through any link contends on the same directory. The caller writes to the same resolved path, so a
// relink cannot move the write out from under the lock.
func (s *Store) lockRules(real string, create bool) (func(), error) {
	return s.lock.acquire(filepath.Dir(real), create)
}
