package mcp

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ripta/rt"
)

// The README states the task window, the key cap, the store cap, the retention, and the width of the
// header cut. Each number is built here from the constant that owns it, so changing a constant fails
// the test until the README follows. The test cannot say whether the surrounding prose still holds.
func TestReadmeStatesTheTaskConstants(t *testing.T) {
	readme := strings.Join(strings.Fields(rt.README), " ")

	retention := "an hour"
	if taskRetention != time.Hour {
		retention = taskRetention.String()
	}

	loc := time.FixedZone("PST", -8*3600)
	notice := taskNotice(time.Date(2026, 12, 21, 20, 41, 0, 0, loc))

	tests := []struct {
		Name   string
		Phrase string
	}{
		{Name: "window", Phrase: fmt.Sprintf("A waiting task expires %d minutes after the later of its creation", int(approvalTaskWindow.Minutes()))},
		{Name: "the notice text", Phrase: notice + "."},
		{Name: "first round keys", Phrase: fmt.Sprintf("The first round needs at most %d input keys.", maxTaskKeys)},
		{Name: "lifetime keys", Phrase: fmt.Sprintf("at most %d input keys per task over the task's whole life", maxTaskKeys)},
		{Name: "a call over the cap", Phrase: fmt.Sprintf("and a call over %d keys", maxTaskKeys)},
		{Name: "later rounds", Phrase: fmt.Sprintf("the task's total stays within %d", maxTaskKeys)},
		{Name: "offer bullet store", Phrase: fmt.Sprintf("The task store, which holds %d tasks, has room.", maxTasks)},
		{Name: "store paragraph", Phrase: fmt.Sprintf("The store holds %d tasks.", maxTasks)},
		{Name: "retention", Phrase: fmt.Sprintf("cg keeps a finished task for %s after a `tasks/get` fetched its terminal status.", retention)},
		{Name: "header cut", Phrase: fmt.Sprintf("cuts a form's header line after %d characters", taskNoticeLimit)},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			if !strings.Contains(readme, test.Phrase) {
				t.Errorf("README lacks %q", test.Phrase)
			}
		})
	}
}
