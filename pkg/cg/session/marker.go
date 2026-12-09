package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/ripta/rt/pkg/cg/model"
)

// MarkerVersion is the version of the marker envelope. The location of the file and the envelope
// fields are fixed once released. Everything a later version adds goes inside a new version.
const MarkerVersion = 1

const (
	maxMarkerBytes = 4096
	maxSessionID   = 256
	maxAncestors   = 64
	staleTempAge   = time.Hour
	tempPrefix     = ".tmp-"
	markerSuffix   = ".json"
)

// ErrNoSession is wrapped by every reason a marker does not name a usable session.
var ErrNoSession = errors.New("no usable session marker")

var (
	errMarkerMissing  = fmt.Errorf("%w: no marker", ErrNoSession)
	errMarkerStale    = fmt.Errorf("%w: the marker belongs to another process that held this pid", ErrNoSession)
	errMarkerUnusable = fmt.Errorf("%w: the marker is malformed", ErrNoSession)
)

// Marker is the file the hook writes for one Claude Code process. The start time ties it to that
// process, so a later process that reuses the pid never reads it.
type Marker struct {
	Version         int       `json:"version"`
	ClaudePid       int       `json:"claude_pid"`
	ClaudeStartedAt time.Time `json:"claude_started_at"`
	SessionID       string    `json:"session_id"`
}

// DefaultDir is where markers live: a sessions directory beside the history log.
func DefaultDir() (string, error) {
	base, err := model.HistoryDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(base, "sessions"), nil
}

func markerPath(dir string, pid int) string {
	return filepath.Join(dir, strconv.Itoa(pid)+markerSuffix)
}

func validSessionID(id string) bool {
	if id == "" || len(id) > maxSessionID {
		return false
	}

	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// WriteMarker replaces the marker for m.ClaudePid whole, through a temporary file and a rename, so
// a reader sees the old file or the new one and never a partial write.
func WriteMarker(dir string, m Marker) error {
	m.Version = MarkerVersion
	if m.ClaudePid <= 0 || !validSessionID(m.SessionID) {
		return fmt.Errorf("refusing to write an invalid marker for pid %d", m.ClaudePid)
	}

	if err := ensureDir(dir); err != nil {
		return err
	}

	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encoding marker: %w", err)
	}

	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return fmt.Errorf("creating marker temp file: %w", err)
	}

	_, werr := tmp.Write(append(body, '\n'))
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("writing marker temp file: %w", err)
	}

	if err := os.Rename(tmp.Name(), markerPath(dir, m.ClaudePid)); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("replacing marker: %w", err)
	}
	return nil
}

func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating sessions dir: %w", err)
	}

	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("checking sessions dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("sessions dir %s is not a directory", dir)
	}

	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("tightening sessions dir: %w", err)
		}
	}
	return nil
}

// readMarkerFile reads and validates the file for pid.
//
// It opens without blocking, so a fifo planted at the path cannot hang the reader. It refuses
// anything but a regular file of bounded size.
func readMarkerFile(dir string, pid int) (Marker, error) {
	fd, err := syscall.Open(markerPath(dir, pid), syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) {
		return Marker{}, errMarkerMissing
	}
	if err != nil {
		return Marker{}, fmt.Errorf("%w: %w", errMarkerUnusable, err)
	}

	f := os.NewFile(uintptr(fd), markerPath(dir, pid))
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return Marker{}, fmt.Errorf("%w: %w", errMarkerUnusable, err)
	}
	if !info.Mode().IsRegular() {
		return Marker{}, fmt.Errorf("%w: not a regular file", errMarkerUnusable)
	}
	if info.Size() > maxMarkerBytes {
		return Marker{}, fmt.Errorf("%w: larger than %d bytes", errMarkerUnusable, maxMarkerBytes)
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxMarkerBytes+1))
	if err != nil {
		return Marker{}, fmt.Errorf("%w: %w", errMarkerUnusable, err)
	}
	if len(raw) > maxMarkerBytes {
		return Marker{}, fmt.Errorf("%w: larger than %d bytes", errMarkerUnusable, maxMarkerBytes)
	}

	var m Marker
	if err := json.Unmarshal(raw, &m); err != nil {
		return Marker{}, fmt.Errorf("%w: %w", errMarkerUnusable, err)
	}
	if m.Version != MarkerVersion {
		return Marker{}, fmt.Errorf("%w: unknown version %d", errMarkerUnusable, m.Version)
	}
	if m.ClaudePid != pid || m.ClaudeStartedAt.IsZero() || !validSessionID(m.SessionID) {
		return Marker{}, fmt.Errorf("%w: missing or mismatched fields", errMarkerUnusable)
	}
	return m, nil
}

// ReadMarker reads the marker for pid and confirms the process that holds pid now is the one that
// wrote it. A marker whose process is gone, or whose start time differs, is stale and reads as no
// session.
func ReadMarker(dir string, pid int, table Table) (Marker, error) {
	m, err := readMarkerFile(dir, pid)
	if err != nil {
		return Marker{}, err
	}

	proc, err := table.Lookup(pid)
	if errors.Is(err, model.ErrProcessGone) {
		return Marker{}, errMarkerStale
	}
	if err != nil {
		return Marker{}, fmt.Errorf("%w: reading process %d: %w", ErrNoSession, pid, err)
	}
	if !sameStart(proc.Started, m.ClaudeStartedAt) {
		return Marker{}, errMarkerStale
	}
	return m, nil
}

// FindMarker finds the marker a server under process self should trust.
//
// It walks self's ancestors from the nearest and returns the first well-formed marker whose start
// time matches its process.
//
// An ancestor with no marker, or a stale one, is passed over. A Claude Code process whose hook
// never ran has none, and the walk then reaches an outer session.
//
// An ancestor whose marker is present and unusable ends the walk with no session. A malformed file
// is no evidence about anyone above it.
func FindMarker(dir string, self int, table Table) (Marker, error) {
	proc, err := table.Lookup(self)
	if err != nil {
		return Marker{}, fmt.Errorf("%w: reading process %d: %w", ErrNoSession, self, err)
	}

	pid := proc.Ppid
	for range maxAncestors {
		if pid <= 1 {
			break
		}

		m, err := ReadMarker(dir, pid, table)
		if err == nil {
			return m, nil
		}
		if !errors.Is(err, errMarkerMissing) && !errors.Is(err, errMarkerStale) {
			return Marker{}, err
		}

		parent, err := table.Lookup(pid)
		if err != nil {
			break
		}
		pid = parent.Ppid
	}
	return Marker{}, errMarkerMissing
}

// PruneMarkers removes the markers of processes that are gone or were replaced under the same pid,
// and temporary files that an interrupted write left behind.
//
// Other names are left alone, and so is a marker for a live pid that this build cannot read.
func PruneMarkers(dir string, table Table, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing sessions dir: %w", err)
	}

	var errs []error
	for _, e := range entries {
		name := e.Name()

		switch {
		case strings.HasPrefix(name, tempPrefix):
			if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > staleTempAge {
				errs = append(errs, removeIfPresent(filepath.Join(dir, name)))
			}

		case strings.HasSuffix(name, markerSuffix):
			pid, err := strconv.Atoi(strings.TrimSuffix(name, markerSuffix))
			if err != nil || pid <= 0 {
				continue
			}

			if markerIsDead(dir, pid, table) {
				errs = append(errs, removeIfPresent(filepath.Join(dir, name)))
			}
		}
	}
	return errors.Join(errs...)
}

// markerIsDead reports a marker that no live Claude Code process owns.
//
// The file is dead when its process is gone, or when a readable envelope shows another process
// now holds the pid. A file that cannot be read stays while the pid is live. A build that reads
// version 1 cannot read a later envelope's start time, so it must not prune what a newer build
// wrote for a live process. A lookup that fails for another reason keeps the file too.
func markerIsDead(dir string, pid int, table Table) bool {
	_, err := table.Lookup(pid)
	if errors.Is(err, model.ErrProcessGone) {
		return true
	}
	if err != nil {
		return false
	}

	_, err = ReadMarker(dir, pid, table)
	return errors.Is(err, errMarkerStale)
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	return nil
}
