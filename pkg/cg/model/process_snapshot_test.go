package model

import (
	"os"
	"runtime"
	"testing"
)

func skipWithoutProcessLookup(t *testing.T) {
	t.Helper()

	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process lookup is not supported on this platform")
	}
}

// LookupProcess and ListProcesses report one start time for one process, which is what lets a
// marker tell a live process from a later one that reused its pid.
func TestProcessSnapshotsAgree(t *testing.T) {
	skipWithoutProcessLookup(t)

	self, err := LookupProcess(os.Getpid())
	if err != nil {
		t.Fatalf("LookupProcess: %v", err)
	}
	if self.Started.IsZero() {
		t.Fatal("start time is zero")
	}
	if self.Ppid != os.Getppid() {
		t.Errorf("ppid = %d, want %d", self.Ppid, os.Getppid())
	}

	all, err := ListProcesses()
	if err != nil {
		t.Fatalf("ListProcesses: %v", err)
	}

	for _, p := range all {
		if p.Pid != self.Pid {
			continue
		}
		if !p.Started.Equal(self.Started) {
			t.Errorf("listed start %v, looked-up start %v", p.Started, self.Started)
		}
		if p.Ppid != self.Ppid {
			t.Errorf("listed ppid %d, looked-up ppid %d", p.Ppid, self.Ppid)
		}
		return
	}
	t.Fatalf("pid %d is missing from the process list", self.Pid)
}
