package approve

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ripta/rt/pkg/cg/model"
)

// loadFreshWithin fails the test when LoadFresh does not return in time. A blocking read of a FIFO
// would hang the call, and the test must say so and not hang with it.
func loadFreshWithin(t *testing.T, ctx context.Context, opts LoadOptions, candidate []byte, hasCandidate bool) FreshLoad {
	t.Helper()

	done := make(chan FreshLoad, 1)
	go func() { done <- LoadFresh(ctx, opts, candidate, hasCandidate) }()

	select {
	case fresh := <-done:
		return fresh
	case <-time.After(5 * time.Second):
		t.Fatal("LoadFresh did not return: a read blocked")

		return FreshLoad{}
	}
}

func assertNotEvaluated(t *testing.T, fresh FreshLoad, wantReason string) {
	t.Helper()

	if fresh.NotEvaluated == nil || fresh.Rules != nil {
		t.Fatalf("fresh = %+v, want a load that was not evaluated and holds no ruleset", fresh)
	}
	if !strings.Contains(fresh.NotEvaluated.Error(), wantReason) {
		t.Errorf("not evaluated = %q, want it to contain %q", fresh.NotEvaluated, wantReason)
	}
	if len(fresh.Issues) != 0 {
		t.Errorf("issues = %+v, want none claimed about a check that did not run", fresh.Issues)
	}
}

func mkfifo(t *testing.T, path string) {
	t.Helper()

	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
}

func TestLoadFreshDoesNotReadAFifoProfile(t *testing.T) {
	f := newSandboxFixture(t)
	mkfifo(t, filepath.Join(f.Root, "go.sb"))

	fresh := loadFreshWithin(t, context.Background(), optionsWith(f, goSandboxYAML), nil, false)

	assertNotEvaluated(t, fresh, "is not a regular file")

	if len(f.Probes) != 0 {
		t.Errorf("probes = %d, want none", len(f.Probes))
	}
}

func TestLoadFreshDoesNotReadANonRegularProjectFile(t *testing.T) {
	t.Run("a FIFO", func(t *testing.T) {
		f := newSandboxFixture(t)
		mkfifo(t, filepath.Join(f.Root, ".cg.yaml"))

		assertNotEvaluated(t, loadFreshWithin(t, context.Background(), f.options(), nil, false), "is not a regular file")
	})

	t.Run("a device, which never ends", func(t *testing.T) {
		f := newSandboxFixture(t)

		opts := f.options()
		opts.ProjectFiles = []string{"/dev/zero"}

		assertNotEvaluated(t, loadFreshWithin(t, context.Background(), opts, nil, false), "is not a regular file")
	})

	t.Run("a FIFO as the global file", func(t *testing.T) {
		f := newSandboxFixture(t)
		mkfifo(t, f.Global)

		assertNotEvaluated(t, loadFreshWithin(t, context.Background(), f.options(), nil, false), "is not a regular file")
	})

	t.Run("a symlink to a FIFO", func(t *testing.T) {
		f := newSandboxFixture(t)

		fifo := filepath.Join(t.TempDir(), "fifo")
		mkfifo(t, fifo)

		if err := os.Symlink(fifo, filepath.Join(f.Root, ".cg.yaml")); err != nil {
			t.Fatal(err)
		}

		assertNotEvaluated(t, loadFreshWithin(t, context.Background(), f.options(), nil, false), "is not a regular file")
	})
}

func TestLoadFreshBoundsWhatItReads(t *testing.T) {
	t.Run("a rules file over the bound", func(t *testing.T) {
		f := newSandboxFixture(t)
		f.write(".cg.yaml", "version: 1\n"+strings.Repeat("#", FreshFileLimit))

		assertNotEvaluated(t, LoadFresh(context.Background(), f.options(), nil, false), "over the")
	})

	t.Run("a rules file at the bound still loads", func(t *testing.T) {
		f := newSandboxFixture(t)
		text := "version: 1\n"
		f.write(".cg.yaml", text+strings.Repeat("#", FreshFileLimit-len(text)))

		if fresh := LoadFresh(context.Background(), f.options(), nil, false); fresh.Rules == nil {
			t.Errorf("fresh = %+v, want a ruleset", fresh)
		}
	})

	t.Run("a profile over the bound", func(t *testing.T) {
		f := newSandboxFixture(t)
		f.write("go.sb", strings.Repeat("a", sandboxArgMax+1))

		assertNotEvaluated(t, LoadFresh(context.Background(), optionsWith(f, goSandboxYAML), nil, false), "over the")
		if len(f.Probes) != 0 {
			t.Errorf("probes = %d, want none", len(f.Probes))
		}
	})

	t.Run("a profile between the argument limit and the bound keeps the load's own error", func(t *testing.T) {
		f := newSandboxFixture(t)
		f.write("go.sb", strings.Repeat("a", sandboxArgMax-sandboxArgMargin+1))

		fresh := LoadFresh(context.Background(), optionsWith(f, goSandboxYAML), nil, false)
		if fresh.NotEvaluated != nil || len(fresh.Issues) != 1 || !strings.Contains(fresh.Issues[0].Message, "argument space") {
			t.Errorf("fresh = %+v, want the existing too-large issue", fresh)
		}
	})
}

func TestLoadFreshCapsTheSandboxesItCompiles(t *testing.T) {
	f := newSandboxFixture(t)
	f.write("go.sb", sandboxProfileText)

	build := func(n int) []byte {
		var b strings.Builder
		b.WriteString("version: 2\nsandboxes:\n")

		for i := 0; i < n; i++ {
			b.WriteString("  s" + string(rune('a'+i/26)) + string(rune('a'+i%26)) + ":\n    seatbelt: {profile: go.sb, already_sandboxed: run}\n")
		}

		return []byte(b.String())
	}

	fresh := LoadFresh(context.Background(), f.options(), build(MaxFreshSandboxes+1), true)
	assertNotEvaluated(t, fresh, "sandboxes")

	if len(f.Probes) != 0 {
		t.Errorf("probes = %d, want none once the cap is over", len(f.Probes))
	}

	f.Probes = nil

	if fresh := LoadFresh(context.Background(), f.options(), build(MaxFreshSandboxes), true); fresh.Rules == nil || len(f.Probes) != MaxFreshSandboxes {
		t.Errorf("issues = %+v, probes = %d, want every definition at the cap compiled", fresh.Issues, len(f.Probes))
	}
}

func TestLoadFreshStopsWhenTheCallEnds(t *testing.T) {
	f := newSandboxFixture(t)
	f.write("go.sb", sandboxProfileText)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	assertNotEvaluated(t, LoadFresh(ctx, optionsWith(f, goSandboxYAML), nil, false), "call ended")

	if len(f.Probes) != 0 {
		t.Errorf("probes = %d, want none after the call ended", len(f.Probes))
	}
}

// With the real probe, a cancelled context must also stop the launcher itself.
func TestProbeSeatbeltContextStopsWithTheCall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if got := model.ProbeSeatbeltContext(ctx, "(version 1)\n(allow default)\n", nil); got.Class == model.SandboxApplies {
		t.Errorf("class = %s, want a cancelled probe not to apply", got.Class)
	}
}

// A root with a symlinked component, such as /tmp on macOS, resolves differently from a file that
// does not exist yet. The absent file must not read as outside the tree, or a broken global layer
// hides behind a withheld project message.
func TestLoadFreshAbsentProjectFileUnderASymlinkedRoot(t *testing.T) {
	f := newSandboxFixture(t)

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(f.Root, link); err != nil {
		t.Fatal(err)
	}

	f.write(f.Global, "version: 9\n")

	opts := f.options()
	opts.ProjectRoot = link

	fresh := LoadFresh(context.Background(), opts, nil, false)
	if fresh.OutsideTree {
		t.Error("an absent project file under a symlinked root reads as outside the tree")
	}
	if len(fresh.Issues) != 1 || fresh.Issues[0].Layer != GlobalLayerLabel || fresh.Issues[0].Redacted {
		t.Errorf("issues = %+v, want the global layer's own problem", fresh.Issues)
	}
}
