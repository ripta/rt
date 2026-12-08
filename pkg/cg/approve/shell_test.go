package approve

import (
	"reflect"
	"testing"
)

type shellCommandsTest struct {
	Name string
	Src  string
	Want [][]string
}

var shellCommandsTests = []shellCommandsTest{
	{Name: "one command", Src: "git status", Want: [][]string{{"git", "status"}}},
	{Name: "chained", Src: "git status && ls | wc -l", Want: [][]string{{"git", "status"}, {"ls"}, {"wc", "-l"}}},
	{Name: "quoting is stripped", Src: `git commit -m "fix && feature"`, Want: [][]string{{"git", "commit", "-m", "fix && feature"}}},
	{Name: "a substitution runs first", Src: "echo $(rm -rf /)", Want: [][]string{{"echo", ""}, {"rm", "-rf", "/"}}},
}

func TestShellCommands(t *testing.T) {
	for _, test := range shellCommandsTests {
		t.Run(test.Name, func(t *testing.T) {
			got, err := ShellCommands(test.Src)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got, test.Want) {
				t.Errorf("ShellCommands(%q) = %q, want %q", test.Src, got, test.Want)
			}
		})
	}

	if _, err := ShellCommands("echo 'open"); err == nil {
		t.Error("an unterminated quote parsed, want an error")
	}
}

type aggregateTest struct {
	In   []Decision
	Want Decision
}

var aggregateTests = []aggregateTest{
	{nil, DecisionRun},
	{[]Decision{DecisionRun, DecisionRun}, DecisionRun},
	{[]Decision{DecisionRun, DecisionPrompt}, DecisionPrompt},
	{[]Decision{DecisionPrompt, DecisionRefuse, DecisionRun}, DecisionRefuse},
}

func TestAggregateDecisions(t *testing.T) {
	for _, test := range aggregateTests {
		if got := AggregateDecisions(test.In); got != test.Want {
			t.Errorf("AggregateDecisions(%v) = %v, want %v", test.In, got, test.Want)
		}
	}
}
