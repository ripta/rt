package session

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"
)

type serverArgvTest struct {
	Name string
	Argv []string
	Want bool
}

var serverArgvTests = []serverArgvTest{
	{Name: "cg mcp", Argv: []string{"/usr/local/bin/cg", "mcp"}, Want: true},
	{Name: "cg mcp with flags", Argv: []string{"cg", "mcp", "--project-root", "/p"}, Want: true},
	{Name: "multicall mount", Argv: []string{"/opt/bin/rt", "cg", "mcp"}, Want: true},
	{Name: "multicall mount with flags", Argv: []string{"rt", "cg", "mcp", "--flag"}, Want: true},
	{Name: "multicall mount under another command word", Argv: []string{"rt", "tools", "cg", "mcp"}, Want: false},
	{Name: "cg run of a command with the words", Argv: []string{"cg", "run", "cg", "mcp"}, Want: false},
	{Name: "cg grep for the words", Argv: []string{"cg", "grep", "cg", "mcp"}, Want: false},
	{Name: "multicall run of a command with the words", Argv: []string{"rt", "cg", "run", "cg", "mcp"}, Want: false},
	{Name: "multicall without the cg mount", Argv: []string{"rt", "grep", "cg", "mcp"}, Want: false},
	{Name: "cg with mcp as a later word", Argv: []string{"cg", "--flag", "mcp"}, Want: false},
	{Name: "other subcommand", Argv: []string{"cg", "run", "--", "ls"}, Want: false},
	{Name: "session start", Argv: []string{"cg", "session", "start"}, Want: false},
	{Name: "wrapper script", Argv: []string{"/bin/sh", "/opt/wrap.sh"}, Want: false},
	{Name: "unrelated command with the words", Argv: []string{"echo", "cg", "mcp"}, Want: false},
	{Name: "editor with the words", Argv: []string{"vim", "cg", "mcp"}, Want: false},
	{Name: "mcp without cg", Argv: []string{"rt", "mcp"}, Want: false},
	{Name: "bare executable", Argv: []string{"cg"}, Want: false},
	{Name: "no argv", Argv: nil, Want: false},
}

func TestIsServerArgv(t *testing.T) {
	for _, test := range serverArgvTests {
		t.Run(test.Name, func(t *testing.T) {
			if got := IsServerArgv(test.Argv); got != test.Want {
				t.Errorf("IsServerArgv(%v) = %v, want %v", test.Argv, got, test.Want)
			}
		})
	}
}

// Claude Code 100 runs a direct server 102 and a wrapped one 104. A second Claude Code 200 runs its
// own server 201, and 105 is a command under 100 that only carries the words.
func twoSessionTable() *fakeTable {
	return newFakeTable(
		proc(100, 1, 0, "claude"),
		proc(101, 100, 0, "/bin/sh", "wrap.sh"),
		proc(102, 100, 0, "/bin/cg", "mcp"),
		proc(103, 101, 0, "sh", "-c", "inner"),
		proc(104, 103, 0, "/bin/rt", "cg", "mcp"),
		proc(105, 100, 0, "echo", "cg", "mcp"),
		proc(200, 1, 0, "claude"),
		proc(201, 200, 0, "/bin/cg", "mcp"),
	)
}

func pidsOf(t *testing.T, table Table, claude int) []int {
	t.Helper()

	servers, err := FindServers(table, claude)
	if err != nil {
		t.Fatal(err)
	}

	var pids []int
	for _, s := range servers {
		pids = append(pids, s.Pid)
	}
	slices.Sort(pids)
	return pids
}

func TestFindServers(t *testing.T) {
	table := twoSessionTable()

	if got, want := pidsOf(t, table, 100), []int{102, 104}; !slices.Equal(got, want) {
		t.Errorf("servers under 100 = %v, want %v", got, want)
	}
	if got, want := pidsOf(t, table, 200), []int{201}; !slices.Equal(got, want) {
		t.Errorf("servers under 200 = %v, want %v", got, want)
	}
	if got := pidsOf(t, table, 300); len(got) != 0 {
		t.Errorf("servers under an unknown pid = %v, want none", got)
	}
}

func TestSignalServersSignalsEveryServerBeneathClaude(t *testing.T) {
	rec := &recorder{}

	sent, err := SignalServers(twoSessionTable(), 100, rec.send, Signal)
	if err != nil {
		t.Fatalf("SignalServers: %v", err)
	}

	if want := []int{102, 104}; !slices.Equal(rec.pids(), want) || !slices.Equal(sortedCopy(sent), want) {
		t.Errorf("signalled %v, reported %v, want %v", rec.pids(), sent, want)
	}
	for _, s := range rec.sent {
		if s.Sig != syscall.SIGUSR1 {
			t.Errorf("sent %v to %d, want SIGUSR1", s.Sig, s.Pid)
		}
	}
}

func sortedCopy(in []int) []int {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

type reusedPidTest struct {
	Name   string
	Change func(t *fakeTable)
	Want   []int
}

// The process table moves between the listing and the signal. Each change is a pid that no longer
// names the process that was listed, and none may be signalled.
var reusedPidTests = []reusedPidTest{
	{
		Name:   "server exited and its pid went to another command",
		Change: func(t *fakeTable) { t.procs[102] = proc(102, 100, time.Hour, "/bin/cg", "mcp") },
		Want:   []int{104},
	},
	{
		Name:   "pid now runs a different program",
		Change: func(t *fakeTable) { t.procs[102] = proc(102, 100, 0, "/usr/bin/vim", "notes") },
		Want:   []int{104},
	},
	{
		Name:   "server was reparented out from under Claude Code",
		Change: func(t *fakeTable) { t.procs[102] = proc(102, 200, 0, "/bin/cg", "mcp") },
		Want:   []int{104},
	},
	{
		Name:   "server is gone",
		Change: func(t *fakeTable) { delete(t.procs, 102) },
		Want:   []int{104},
	},
	{
		Name:   "an intermediate wrapper left the tree",
		Change: func(t *fakeTable) { delete(t.procs, 103) },
		Want:   []int{102},
	},
	{
		Name:   "nothing changed",
		Change: func(t *fakeTable) {},
		Want:   []int{102, 104},
	},
}

func TestSignalServersNeverSignalsAReusedPid(t *testing.T) {
	for _, test := range reusedPidTests {
		t.Run(test.Name, func(t *testing.T) {
			table := twoSessionTable()
			table.afterList = func(tab *fakeTable) {
				tab.afterList = nil
				test.Change(tab)
			}

			rec := &recorder{}
			if _, err := SignalServers(table, 100, rec.send, Signal); err != nil {
				t.Fatalf("SignalServers: %v", err)
			}
			if !slices.Equal(rec.pids(), test.Want) {
				t.Errorf("signalled %v, want %v", rec.pids(), test.Want)
			}
		})
	}
}

func TestSignalServersReportsFailuresAndIgnoresAGoneProcess(t *testing.T) {
	boom := errors.New("operation not permitted")
	rec := &recorder{failWith: map[int]error{102: boom, 104: syscall.ESRCH}}

	sent, err := SignalServers(twoSessionTable(), 100, rec.send, Signal)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap %v", err, boom)
	}
	if len(sent) != 0 {
		t.Errorf("reported %v as signalled", sent)
	}
}

const helperEnv = "CG_SESSION_TEST_NO_HANDLER_SERVER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		runNoHandlerServer()
		return
	}
	os.Exit(m.Run())
}

// runNoHandlerServer stands in for a server of an older build. It installs no handler for the
// signal and answers each line it reads. Reaching the answer shows the signal did not end it.
func runNoHandlerServer() {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		os.Stdout.WriteString("alive\n")
	}
}

// A new hook signalling an old server does nothing. The Go runtime catches SIGUSR1 and takes no
// action when the program installed no handler, so the old server keeps serving. This is the one
// test here that signals a real process, and it signals only the child it started.
func TestUnhandledSignalLeavesAGoServerRunning(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), helperEnv+"=1")

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	out := bufio.NewScanner(stdout)
	ping := func() bool {
		if _, err := stdin.Write([]byte("ping\n")); err != nil {
			return false
		}
		return out.Scan() && out.Text() == "alive"
	}

	if !ping() {
		t.Fatal("the helper did not answer before the signal")
	}

	if err := SystemSender(cmd.Process.Pid, Signal); err != nil {
		t.Fatalf("signalling the helper: %v", err)
	}

	if !ping() {
		t.Fatal("the helper stopped answering after SIGUSR1")
	}

	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("the helper exited with %v, want a clean exit", err)
	}
}
