package session

import (
	"fmt"
	"sort"
	"syscall"
	"time"

	"github.com/ripta/rt/pkg/cg/model"
)

var epoch = time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

// fakeTable is a process table in memory. afterList runs once the list is taken, so a test can
// change the table between a listing and the lookups that confirm it.
type fakeTable struct {
	procs     map[int]model.Process
	afterList func(t *fakeTable)
}

func newFakeTable(procs ...model.Process) *fakeTable {
	t := &fakeTable{procs: map[int]model.Process{}}
	for _, p := range procs {
		t.procs[p.Pid] = p
	}
	return t
}

func (t *fakeTable) Lookup(pid int) (model.Process, error) {
	p, ok := t.procs[pid]
	if !ok {
		return model.Process{}, model.ErrProcessGone
	}
	return p, nil
}

func (t *fakeTable) List() ([]model.Process, error) {
	pids := make([]int, 0, len(t.procs))
	for pid := range t.procs {
		pids = append(pids, pid)
	}
	sort.Ints(pids)

	out := make([]model.Process, 0, len(pids))
	for _, pid := range pids {
		out = append(out, t.procs[pid])
	}

	if t.afterList != nil {
		t.afterList(t)
	}
	return out, nil
}

func proc(pid, ppid int, started time.Duration, argv ...string) model.Process {
	return model.Process{Pid: pid, Ppid: ppid, Started: epoch.Add(started), Argv: argv}
}

type sentSignal struct {
	Pid int
	Sig syscall.Signal
}

// recorder is a Sender that records instead of signalling. Pids in failWith return its error.
type recorder struct {
	sent     []sentSignal
	failWith map[int]error
}

func (r *recorder) send(pid int, sig syscall.Signal) error {
	if err := r.failWith[pid]; err != nil {
		return err
	}
	r.sent = append(r.sent, sentSignal{Pid: pid, Sig: sig})
	return nil
}

func (r *recorder) pids() []int {
	var out []int
	for _, s := range r.sent {
		out = append(out, s.Pid)
	}
	sort.Ints(out)
	return out
}

func (r *recorder) String() string { return fmt.Sprint(r.sent) }
