package mcp

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

const (
	// pendingTTL is how long a pending approval stays redeemable. A dialog left open this long is
	// almost certainly abandoned.
	pendingTTL = 30 * time.Minute

	// maxPending bounds memory when a client abandons many calls in a row.
	maxPending = 32

	// nonceBytes is the entropy of a nonce. The nonce is an opaque lookup key, so it carries no
	// information about the command it guards.
	nonceBytes = 16
)

// ErrPendingApproval is wrapped by every refusal from the pending store. Its text tells the
// caller what to do next, because the retry is the only place the user sees it.
var ErrPendingApproval = fmt.Errorf("approval is no longer pending; call the tool again to be prompted afresh")

// pendingCommand is what the gate worked out for one command in a pending call. The retry
// reuses it instead of resolving and suggesting again, so it applies the same rule the user was
// shown.
type pendingCommand struct {
	Resolution *model.Resolution

	// Suggestion is the rule the form pre-filled. The retry checks the user's edit against the
	// command and infers the kind from it, so no kind is stored here.
	Suggestion approve.Suggestion

	// PromptOffset is the offset into the typed argv of the command the form asked about. It is
	// 0 for the whole command, and past 0 for the inner command a wrapper rule peeled.
	PromptOffset int

	// Chain holds the resolution of each inner layer the first round's verdict walked. The retry
	// resolves those layers again and refuses when any now names a different executable.
	Chain []pendingLayer

	// Prompted reports whether the first round asked the user about this command. The retry
	// refuses a command that now needs a prompt but was not asked about, because there is no
	// answer to read for it.
	Prompted bool

	// Form is the id of the approval form that covered this command, empty when it was not
	// prompted. Several commands share a form, and the retry reads their answer through it.
	Form string

	// NestedForm is the id of the sandbox form that asked whether to run this command without its
	// profile, empty when it was not asked. NestedSandbox is the sandbox the form named. The retry
	// refuses a command whose deciding rule now names a different one.
	NestedForm    string
	NestedSandbox string
}

// pendingLayer is the resolution of one inner command of a wrapper chain, at its offset into
// the typed argv.
type pendingLayer struct {
	Offset     int
	Resolution *model.Resolution
}

// pendingEntry records a call that is waiting on the user. Tool, Argvs, Cwd, Env, and Args are
// what the retry must repeat exactly. The remaining fields carry what the first round showed the
// user.
type pendingEntry struct {
	Tool  string
	Argvs [][]string
	Cwd   string
	Env   map[string]string

	// Args is the canonical JSON of the whole tool input. Argvs holds only the distinct commands
	// the gate asked about, so without Args a retry could keep the answer and change what runs
	// around it, such as a pool's repeat count or duplicate commands.
	Args []byte

	// Commands runs parallel to Argvs.
	Commands []pendingCommand

	// DivergenceSnapshot is the project rules file content on disk when the first round was
	// built, and nil when the file was absent. The retry compares it with the file as it is
	// then, so a change in between skips the remember whether or not the user was shown a diff.
	DivergenceSnapshot []byte

	// Diverged reports whether that content differed from what cg loaded, so the first round
	// carried the trailing divergence form.
	Diverged bool

	// Unreadable reports that the file could not be read when the first round was built, so
	// DivergenceSnapshot says nothing. The retry skips the remember.
	Unreadable bool

	// SessionEpoch is the session layer's epoch when the first round was built. A session remember
	// is refused when a signal bumped the epoch since. It stays the first round's epoch for the whole
	// carried round, so a form asked again cannot remember into a session the first form never saw.
	SessionEpoch uint64

	// SessionOffered reports whether the forms of the current round offered the session choice. A
	// session answer on a form that did not offer it reads as no.
	SessionOffered bool

	// Carry is set on an entry minted for a later round. It holds what the earlier rounds
	// settled, so the later one asks only about the forms that still need an answer.
	Carry *carriedRound

	expires time.Time
}

// pendingStore holds approvals that are waiting on the user, keyed by nonce. It lives in memory
// only. A restart drops every entry, which costs one repeated prompt and keeps a stale approval
// from running after the server comes back.
type pendingStore struct {
	mu      sync.Mutex
	entries map[string]*pendingEntry
	order   []string

	// now is a seam for tests. Nil means time.Now.
	now func() time.Time
}

func newPendingStore() *pendingStore {
	return &pendingStore{entries: make(map[string]*pendingEntry)}
}

func (s *pendingStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}

	return time.Now()
}

// add stores a copy of the entry and returns the nonce that redeems it. Expired entries are swept
// first. When the store is still full, the oldest entries are evicted to make room.
func (s *pendingStore) add(e pendingEntry) (string, error) {
	nonce, err := newNonce()
	if err != nil {
		return "", err
	}

	stored := e
	stored.Argvs = cloneArgvs(e.Argvs)
	stored.Env = maps.Clone(e.Env)
	stored.Args = slices.Clone(e.Args)
	stored.Commands = cloneCommands(e.Commands)
	stored.DivergenceSnapshot = slices.Clone(e.DivergenceSnapshot)
	stored.Carry = e.Carry.clone()
	stored.expires = s.clock().Add(pendingTTL)

	s.mu.Lock()
	defer s.mu.Unlock()

	s.sweepLocked()
	for len(s.order) >= maxPending {
		delete(s.entries, s.order[0])
		s.order = s.order[1:]
	}

	s.entries[nonce] = &stored
	s.order = append(s.order, nonce)

	return nonce, nil
}

// take redeems a nonce. The entry is deleted on lookup whether or not the call matches, so a
// nonce can be tried once and a wrong guess cannot be retried with corrected arguments.
func (s *pendingStore) take(nonce, tool string, argvs [][]string, cwd string, env map[string]string, args []byte) (*pendingEntry, error) {
	s.mu.Lock()
	e, ok := s.entries[nonce]
	if ok {
		delete(s.entries, nonce)
		s.order = slices.DeleteFunc(s.order, func(n string) bool { return n == nonce })
	}
	s.mu.Unlock()

	if !ok {
		return nil, fmt.Errorf("%w: no pending approval found", ErrPendingApproval)
	}

	if !s.clock().Before(e.expires) {
		return nil, fmt.Errorf("%w: the approval expired", ErrPendingApproval)
	}

	// A nil map and an empty map both mean no overrides, and a JSON round trip can turn one into
	// the other. maps.Equal treats them as equal.
	if e.Tool != tool || e.Cwd != cwd || !maps.Equal(e.Env, env) || !slices.EqualFunc(e.Argvs, argvs, slices.Equal) || !bytes.Equal(e.Args, args) {
		return nil, fmt.Errorf("%w: the call differs from the one that was approved", ErrPendingApproval)
	}

	return e, nil
}

func (s *pendingStore) sweepLocked() {
	now := s.clock()
	kept := s.order[:0]
	for _, nonce := range s.order {
		if now.Before(s.entries[nonce].expires) {
			kept = append(kept, nonce)
			continue
		}

		delete(s.entries, nonce)
	}

	s.order = kept
}

func newNonce() (string, error) {
	b := make([]byte, nonceBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("minting approval nonce: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(b), nil
}

func cloneCommands(cmds []pendingCommand) []pendingCommand {
	if cmds == nil {
		return nil
	}

	out := make([]pendingCommand, len(cmds))
	for i, c := range cmds {
		out[i].Prompted = c.Prompted
		out[i].Form = c.Form
		out[i].NestedForm = c.NestedForm
		out[i].NestedSandbox = c.NestedSandbox
		out[i].PromptOffset = c.PromptOffset
		out[i].Suggestion = c.Suggestion
		out[i].Suggestion.Tokens = slices.Clone(c.Suggestion.Tokens)
		out[i].Resolution = cloneResolution(c.Resolution)

		for _, l := range c.Chain {
			out[i].Chain = append(out[i].Chain, pendingLayer{Offset: l.Offset, Resolution: cloneResolution(l.Resolution)})
		}
	}

	return out
}

func cloneResolution(res *model.Resolution) *model.Resolution {
	if res == nil {
		return nil
	}

	r := *res
	r.Argv = slices.Clone(res.Argv)

	return &r
}

func cloneArgvs(argvs [][]string) [][]string {
	if argvs == nil {
		return nil
	}

	out := make([][]string, len(argvs))
	for i, argv := range argvs {
		out[i] = slices.Clone(argv)
	}

	return out
}

// carriedRound is what an input-required round hands to the next one. Commands, Argvs, and the
// call's arguments already ride in the entry itself, so this holds only the answers.
//
// Nothing runs and nothing is written between rounds. Rules, Divergence, and Notes wait here until
// the last round resolves, which then writes every remember at once.
type carriedRound struct {
	// Rules are the remembers that passed so far. Their retryable flags are kept.
	Rules []rememberRule

	// Notes are the warnings earlier rounds produced for the final result.
	Notes []string

	// Divergence is the first round's divergence answer, resolved whenever the entry Diverged. The
	// later round has no divergence form to read it from, and a form asked again can switch to a
	// project remember there, so the answer cannot wait for a project rule to exist.
	Divergence *divergenceOutcome

	// Approved holds the indexes of the commands an earlier round actually got an accept for, from a
	// rule form or a sandbox form. A command the later round still needs, but that is neither here nor
	// in a failed form, was allowed by a rule when the earlier round ran. Nobody approved it.
	Approved []int

	// Failed maps the id of each form the round asks again to what that form shows.
	Failed map[string]askAgain
}

// divergenceOutcome is how the divergence form was answered. A negative Strategy means the
// remembers that save to the project file are skipped, and Warning is the note a skip carries.
type divergenceOutcome struct {
	Strategy approve.WriteStrategy
	Warning  string
}

// askAgain is what a form asked again shows.
type askAgain struct {
	// Scope is the choice the failed form carried. The form shows it selected again.
	Scope rememberScope

	// Prefill is the failed edit, or nil when the field holds the original suggestion.
	Prefill []string

	// ExtraArgs is the allow-extra-arguments box as the user left it.
	ExtraArgs bool

	// Note says why the edit failed.
	Note string
}

func (c *carriedRound) clone() *carriedRound {
	if c == nil {
		return nil
	}

	out := &carriedRound{
		Rules:    make([]rememberRule, len(c.Rules)),
		Notes:    slices.Clone(c.Notes),
		Approved: slices.Clone(c.Approved),
		Failed:   make(map[string]askAgain, len(c.Failed)),
	}

	if c.Divergence != nil {
		d := *c.Divergence
		out.Divergence = &d
	}

	for i, rule := range c.Rules {
		out.Rules[i] = rule
		out.Rules[i].Tokens = slices.Clone(rule.Tokens)
	}

	for id, again := range c.Failed {
		again.Prefill = slices.Clone(again.Prefill)
		out.Failed[id] = again
	}

	return out
}
