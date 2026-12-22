package mcp

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestTaskIDs proves task ids are unique, carry 16 random bytes, and stay under Claude Code's limit of
// 128 characters. A shorter id would weaken the id's part as the pending entry's nonce.
func TestTaskIDs(t *testing.T) {
	seen := map[string]bool{}

	for range 500 {
		id, err := newTaskID()
		if err != nil {
			t.Fatalf("newTaskID: %v", err)
		}

		if seen[id] {
			t.Fatalf("id %s repeated", id)
		}
		seen[id] = true

		raw, ok := strings.CutPrefix(id, taskIDPrefix)
		if !ok {
			t.Fatalf("id %s lacks the prefix %s", id, taskIDPrefix)
		}

		b, err := hex.DecodeString(raw)
		if err != nil || len(b) != 16 {
			t.Fatalf("id %s decodes to %d bytes (%v), want 16", id, len(b), err)
		}

		if len(id) >= 128 {
			t.Fatalf("id %s has %d characters, want under 128", id, len(id))
		}
	}
}

func taskPresent(l *taskLayer, id string) bool {
	return l.store.lookup(id) != nil
}

// TestTaskRetentionKeepsAFetchedTaskForAnHour proves a finished task stays for an hour after a client
// fetched it, and goes at the next create once the hour has passed. A task nobody fetched stays
// past the hour while the store has room. It would catch a store that drops a refusal the client has
// not read yet.
func TestTaskRetentionKeepsAFetchedTaskForAnHour(t *testing.T) {
	l, clock := newTestLayer()

	fetched := mustCreate(t, l, workingSpec(&fakeTaskKind{}))
	unfetched := mustCreate(t, l, workingSpec(&fakeTaskKind{}))

	fetched.finishWorking(fakeCompleted("a"))
	unfetched.finishWorking(fakeCompleted("b"))
	mustGet(t, l, fetched.id)

	clock.Advance(taskRetention - time.Second)
	mustCreate(t, l, workingSpec(&fakeTaskKind{}))

	if !taskPresent(l, fetched.id) {
		t.Fatal("a fetched task went before its hour was up")
	}

	clock.Advance(time.Second)
	mustCreate(t, l, workingSpec(&fakeTaskKind{}))

	if taskPresent(l, fetched.id) {
		t.Error("a fetched task stayed past its hour")
	}

	clock.Advance(24 * time.Hour)
	mustCreate(t, l, workingSpec(&fakeTaskKind{}))

	if !taskPresent(l, unfetched.id) {
		t.Error("an unfetched finished task was dropped with room to spare")
	}
}

// TestTaskCapDropOrder proves what the cap drops, in order: fetched tasks, oldest fetch first, then
// unfetched tasks where nothing ran, then unfetched tasks with a run result, oldest finish first. It
// also proves the cap wins over the hour, and that once only waiting and working tasks remain the
// store is full and drops none. It would catch a cap that drops a run result a client has not
// fetched while a refusal that is safe to retry survives.
func TestTaskCapDropOrder(t *testing.T) {
	l, clock := newTestLayer()

	finished := map[string]*taskRecord{}
	for _, name := range []string{"run-result", "nothing-ran", "fetched-old", "fetched-new"} {
		finished[name] = mustCreate(t, l, workingSpec(&fakeTaskKind{}))
	}

	var live []string
	for range maxTasks - len(finished) {
		live = append(live, mustCreate(t, l, workingSpec(&fakeTaskKind{})).id)
	}

	finished["run-result"].finishWorking(fakeCompleted("ran"))
	clock.Advance(time.Second)
	finished["nothing-ran"].finishWorking(taskOutcome{Status: taskFailed, Message: "nothing ran", NothingRan: true})

	clock.Advance(time.Second)
	finished["fetched-new"].finishWorking(fakeCompleted("x"))
	finished["fetched-old"].finishWorking(fakeCompleted("y"))

	mustGet(t, l, finished["fetched-old"].id)
	clock.Advance(time.Minute)
	mustGet(t, l, finished["fetched-new"].id)

	if n := len(l.store.tasks); n != maxTasks {
		t.Fatalf("store holds %d tasks, want %d", n, maxTasks)
	}

	order := []string{"fetched-old", "fetched-new", "nothing-ran", "run-result"}

	for i, want := range order {
		mustCreate(t, l, workingSpec(&fakeTaskKind{}))

		for j, name := range order {
			if gone := !taskPresent(l, finished[name].id); gone != (j <= i) {
				t.Fatalf("after drop %d (%s): %s gone = %v, want %v", i+1, want, name, gone, j <= i)
			}
		}
	}

	_, err := l.store.create(workingSpec(&fakeTaskKind{}))
	if !errors.Is(err, errTaskStoreFull) {
		t.Fatalf("err = %v, want errTaskStoreFull once only working tasks are left", err)
	}

	for _, id := range live {
		if !taskPresent(l, id) {
			t.Errorf("working task %s was dropped for the cap", id)
		}
	}
}

// TestTaskCapNeverDropsALiveTask proves a store whose slots all wait or work refuses a new task and
// drops none, whatever the kind. The caller then answers the call synchronously. It would catch a cap
// that ends a question a person is reading to make room.
func TestTaskCapNeverDropsALiveTask(t *testing.T) {
	l, _ := newTestLayer()

	var ids []string
	for i := range maxTasks {
		if i%2 == 0 {
			ids = append(ids, mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 1)).id)
		} else {
			ids = append(ids, mustCreate(t, l, workingSpec(&fakeTaskKind{})).id)
		}
	}

	if _, err := l.store.create(workingSpec(&fakeTaskKind{})); !errors.Is(err, errTaskStoreFull) {
		t.Fatalf("err = %v, want errTaskStoreFull", err)
	}

	for _, id := range ids {
		if !taskPresent(l, id) {
			t.Errorf("live task %s was dropped", id)
		}
	}
}

// TestTaskCapSettlesAnOverdueTaskBeforeDroppingIt proves a task whose deadline passed counts as finished
// for the cap though no client polled it, and that its expiry runs first with the answers already
// accepted, so a kind can write them. It would catch a drop that loses the remembers the user accepted.
func TestTaskCapSettlesAnOverdueTaskBeforeDroppingIt(t *testing.T) {
	l, clock := newTestLayer()

	kind := &fakeTaskKind{}
	spec := waitingSpec(kind, 2)
	spec.After = 5 * time.Minute
	overdue := mustCreate(t, l, spec)

	updateKeys(t, l, overdue.id, taskProbeKey(1))

	for range maxTasks - 1 {
		mustCreate(t, l, workingSpec(&fakeTaskKind{}))
	}

	clock.Advance(5 * time.Minute)
	mustCreate(t, l, workingSpec(&fakeTaskKind{}))

	if taskPresent(l, overdue.id) {
		t.Fatal("the overdue task kept its slot")
	}

	if len(kind.expiredViews) != 1 {
		t.Fatalf("Expire ran %d times, want once before the drop", len(kind.expiredViews))
	}

	if v := kind.expiredViews[0]; len(v.Answers) != 1 || v.Answers[taskProbeKey(1)] == nil || len(v.Outstanding) != 1 {
		t.Errorf("Expire saw %+v, want the one answer already accepted", v)
	}
}

// TestTaskStoreRejectsABadSpec proves the store refuses a spec that would leave a task nobody can end.
func TestTaskStoreRejectsABadSpec(t *testing.T) {
	l, _ := newTestLayer()

	for name, spec := range map[string]taskSpec{
		"no kind":              {Status: taskWorking},
		"bad status":           {Kind: &fakeTaskKind{}, Status: taskCompleted},
		"waiting with no form": {Kind: &fakeTaskKind{}, Status: taskInputRequired, Forms: map[string]*mcpsdk.ElicitParams{}},
	} {
		if _, err := l.store.create(spec); err == nil {
			t.Errorf("%s: err = nil, want an error", name)
		}
	}
}
