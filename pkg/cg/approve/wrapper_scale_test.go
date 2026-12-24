package approve

import (
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/ripta/rt/pkg/cg/model"
)

// longChainAllocBound is far above what a near-linear evaluation of a 10k-token
// chain allocates, and far below the gigabyte a per-layer copy of the argv cost.
const longChainAllocBound = 64 << 20

func TestEvaluateLongWrapperChainStaysNearLinear(t *testing.T) {
	// Not parallel: the measurement reads process-wide allocation counters.
	const tokens = 10000

	argv := slices.Repeat([]string{"nice"}, tokens)
	argv = append(argv, "make")

	tt := wrapperTest{allow: []Rule{wrapperRule("nice"), prefixRule("make")}}
	rs := buildWrapperRuleset(tt, false)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	got := rs.Evaluate(Subject{Argv: argv, Canonical: argv}, nil, nil)

	runtime.ReadMemStats(&after)

	if got.Decision != DecisionRun || len(got.Chain) != tokens+1 {
		t.Fatalf("verdict = %v with chain %d, want run with %d layers", got.Decision, len(got.Chain), tokens+1)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > longChainAllocBound {
		t.Errorf("evaluating a %d-token chain allocated %d bytes, want under %d", tokens, alloc, longChainAllocBound)
	}
}

// TestEvaluateFailedRuleChainStaysPolynomial catches the outcomes carried for failed rules doubling
// with every wrapper. Each layer's allow ties with the chain behind it and ranks unlike its
// neighbours, so every path through the layers collects a different list of member ranks.
func TestEvaluateFailedRuleChainStaysPolynomial(t *testing.T) {
	// Not parallel: the measurement reads process-wide allocation counters.
	const pairs = 12

	argv := slices.Repeat([]string{"/usr/bin/nice", "/opt/mywatch"}, pairs)
	argv = append(argv, "/opt/make")

	tt := wrapperTest{allow: []Rule{
		wrapperRule("/usr/bin/nice"), wrapperRule("/usr/bin/nice", "/opt/mywatch"), wrapperRule("/opt/mywatch"), prefixRule("/opt/make"),
	}}
	for i := range tt.allow {
		tt.allow[i].layer = layerProject
	}
	for i := range 2 * pairs {
		tokens := append([]string{filepath.Base(argv[i])}, argv[i+1:]...)
		rule := Rule{Exact: tokens, kind: KindExact, layer: []ruleLayer{layerProject, layerGlobal, layerUnset}[i%3]}
		tt.allow = append(tt.allow, rule)
	}
	rs := buildWrapperRuleset(tt, false)

	resolve := func(inner []string) *model.Resolution {
		res := &model.Resolution{Argv: inner, Canonical: inner[0]}
		if inner[0] == "/opt/mywatch" {
			res.Resolved = "/usr/bin/watch"
		}

		return res
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	got := rs.Evaluate(Subject{Argv: argv, Canonical: argv}, nil, resolve)

	runtime.ReadMemStats(&after)

	if len(got.Skipped) == 0 {
		t.Fatal("skipped = none, want the wrapper rules that reach watch to fail")
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > longChainAllocBound {
		t.Errorf("evaluating a %d-token chain of failed rules allocated %d bytes, want under %d", len(argv), alloc, longChainAllocBound)
	}
}
