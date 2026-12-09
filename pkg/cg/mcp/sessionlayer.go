package mcp

import (
	"errors"
	"slices"
	"sync"

	"github.com/ripta/rt/pkg/cg/approve"
)

// maxLeftSessions bounds the sessions the layer remembers having seen the marker leave. A process that
// can rewrite the marker with fresh ids must not grow the server's memory. Past the bound the layer is
// unavailable until the server restarts.
const maxLeftSessions = 1024

// The reasons a session layer is unusable, in the words cg_info shows.
const (
	reasonNoReader    = "this server has no way to read a session marker"
	reasonNoMarker    = "no usable session marker names the Claude Code session this server runs under"
	reasonLeftSession = "the marker names a session this server already saw it leave, so a reconnect with /mcp is needed to start a fresh session layer"
	reasonLeftFull    = "this server has seen the marker name too many sessions, so a reconnect with /mcp is needed to start a fresh session layer"
)

var (
	// errSessionGone is returned when a signal dropped the session's rules after the form that
	// offered the remember was built.
	errSessionGone = errors.New("the session ended after this approval was asked, so the rule was not remembered for the session")

	// errNoSession is returned when no usable session names where a rule would be held.
	errNoSession = errors.New("no usable session marker names the current session, so the rule was not remembered for the session")
)

// markerReader returns the session id the marker names for this server's Claude Code process. Any
// error means there is no usable session. The reader is injected, so the layer holds no file or
// process access and a test scripts what it names.
type markerReader func() (string, error)

// sessionRule is a remembered rule and the session it belongs to. Tokens are the tokens as the user
// approved them, and Rule is the compiled rule, in the session layer.
type sessionRule struct {
	Session string
	Kind    approve.RuleKind
	Tokens  []string
	Rule    approve.Rule
}

// sessionView is what one read of the layer saw. Session is empty when the layer is unusable, and
// Reason says why. Rules are copies, and hold only rules tagged with Session.
type sessionView struct {
	Session string
	Reason  string
	Epoch   uint64
	Rules   []sessionRule
}

// allows lists the compiled rules of the view.
func (v sessionView) allows() []approve.Rule {
	out := make([]approve.Rule, len(v.Rules))
	for i, r := range v.Rules {
		out[i] = r.Rule
	}

	return out
}

// sessionLayer holds the rules remembered for the current Claude Code session, in memory only.
//
// One mutex guards every field. The layer is a leaf: it never calls the store or the pending store
// while it holds the lock. A zero or nil layer has no marker reader, so it is unusable and holds
// nothing, and a gate built without one never has a session rule.
//
// A rule lives only while the marker names its session. A read that finds another session deletes the
// rules and remembers the old session as left, so the old session never applies again, even when the
// marker moves back. A read that finds no usable marker deletes the rules without that mark. The
// signal handler calls clear, which deletes every rule and bumps the epoch.
type sessionLayer struct {
	mu sync.Mutex

	read    markerReader
	epoch   uint64
	current string
	rules   []sessionRule
	left    map[string]struct{}
	full    bool
}

func newSessionLayer(read markerReader) *sessionLayer {
	return &sessionLayer{read: read, left: make(map[string]struct{})}
}

func unusableView(reason string, epoch uint64) sessionView {
	return sessionView{Reason: reason, Epoch: epoch}
}

// observe reads the marker once and returns the layer's view of it. It is the only way anything
// learns the session.
func (l *sessionLayer) observe() sessionView {
	if l == nil {
		return unusableView(reasonNoReader, 0)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	return l.observeLocked()
}

func (l *sessionLayer) observeLocked() sessionView {
	if l.read == nil {
		l.rules = nil

		return unusableView(reasonNoReader, l.epoch)
	}

	id, err := l.read()
	if err != nil || id == "" {
		l.rules = nil

		return unusableView(reasonNoMarker, l.epoch)
	}

	if id != l.current {
		if l.current != "" {
			l.markLeft(l.current)

			// A form built in the old session must not remember into the new one, whether or not
			// the signal arrived.
			l.epoch++
		}

		l.rules = nil
		l.current = id
	}

	if l.full {
		return unusableView(reasonLeftFull, l.epoch)
	}
	if _, gone := l.left[id]; gone {
		return unusableView(reasonLeftSession, l.epoch)
	}

	return l.viewLocked(id)
}

func (l *sessionLayer) markLeft(id string) {
	if l.left == nil {
		l.left = make(map[string]struct{})
	}

	if len(l.left) >= maxLeftSessions {
		l.full = true

		return
	}

	l.left[id] = struct{}{}
}

// clear drops every rule and bumps the epoch. It does no I/O and cannot fail, so the signal handler
// never leaves a rule behind because a read failed.
//
// A form built before the call carries the old epoch, so its remember is refused.
func (l *sessionLayer) clear() {
	if l == nil {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	l.rules = nil
	l.epoch++
}

// remember adds rules to the session the marker names now. formEpoch is the epoch the approval form
// was built at.
//
// One lock hold covers the read, the epoch check, and the append. A signal therefore lands wholly
// before it, so no rule is held, or wholly after it, so the rule is dropped.
func (l *sessionLayer) remember(formEpoch uint64, rules ...sessionRule) (sessionView, error) {
	if l == nil {
		return unusableView(reasonNoReader, 0), errNoSession
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	view := l.observeLocked()

	if formEpoch != l.epoch {
		return view, errSessionGone
	}
	if view.Session == "" {
		return view, errNoSession
	}

	for _, r := range rules {
		r.Session = view.Session

		dup := slices.ContainsFunc(l.rules, func(have sessionRule) bool {
			return have.Session == r.Session && approve.SamePayload(&have.Rule, &r.Rule)
		})
		if !dup {
			l.rules = append(l.rules, r)
		}
	}

	return l.viewLocked(view.Session), nil
}

// viewLocked builds the view of a session the marker names, holding only the rules tagged with it.
// The tag filter repeats what the deletion on a session change already did, so a rule of another
// session cannot show even if a code path forgot to delete it.
func (l *sessionLayer) viewLocked(id string) sessionView {
	view := sessionView{Session: id, Epoch: l.epoch}
	for _, r := range l.rules {
		if r.Session == id {
			view.Rules = append(view.Rules, r)
		}
	}

	return view
}
