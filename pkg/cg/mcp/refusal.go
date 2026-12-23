package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// refusalPrefix starts the last line of every gate refusal. A client that wants to tell a refusal
// from another failure, and to know which command was refused, reads that line and nothing else.
const refusalPrefix = "cg-refusal: "

// refusalVersion is the version of the trailer's JSON. A breaking change to a field or to a reason
// code bumps it. A field added to the object does not.
const refusalVersion = 1

// refusalReason is the machine-readable cause of a refusal. One code stands for one real path.
type refusalReason string

const (
	// reasonDeclined is a command the user declined at an approval prompt.
	reasonDeclined refusalReason = "declined"

	// reasonDeny is a command a deny rule refuses.
	reasonDeny refusalReason = "deny"

	// reasonRestrict is a command a restrict rule refuses.
	reasonRestrict refusalReason = "restrict"

	// reasonUnsafeEnv is a command whose env override sets a variable no rule permits.
	reasonUnsafeEnv refusalReason = "unsafe_env"

	// reasonNoPrompt is a command that needs approval when the client cannot prompt.
	reasonNoPrompt refusalReason = "no_prompt"

	// reasonSandbox is a command whose sandbox cannot be applied.
	reasonSandbox refusalReason = "sandbox"

	// reasonSandboxDeclined is a command the user would not let run without its sandbox.
	reasonSandboxDeclined refusalReason = "sandbox_declined"

	// reasonStale is an approval that no longer describes the call.
	reasonStale refusalReason = "stale"

	// reasonTie is a command that equally specific allow rules disagree on.
	reasonTie refusalReason = "tie"

	// reasonUnanswered is an approval nobody answered by its deadline. It is not a decline, and it
	// never asks the caller to try again: a person who is away would get the same prompt stacked.
	reasonUnanswered refusalReason = "unanswered"

	// reasonInternal is a failure of cg itself. A refusal with no other code gets this one.
	reasonInternal refusalReason = "internal"
)

// gateRefusal is a refusal that ends with the machine-readable trailer. Its text is the reason a
// person reads, then the trailer. It unwraps to the reason, so errors.Is and errors.As see through
// it.
type gateRefusal struct {
	reason refusalReason
	argvs  [][]string
	err    error
}

func (e *gateRefusal) Error() string {
	return e.err.Error() + "\n" + refusalTrailer(e.reason, e.argvs)
}

func (e *gateRefusal) Unwrap() error { return e.err }

// refuse wraps err as a refusal of the call's commands. With no index it names every command of the
// call. Otherwise it names the listed ones, in command order.
func refuse(reason refusalReason, call approvalCall, err error, idx ...int) error {
	if len(idx) == 0 {
		return refuseArgvs(reason, call.Argvs, err)
	}

	sorted := slices.Clone(idx)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)

	argvs := make([][]string, 0, len(sorted))
	for _, i := range sorted {
		if i >= 0 && i < len(call.Argvs) {
			argvs = append(argvs, call.Argvs[i])
		}
	}

	return refuseArgvs(reason, argvs, err)
}

// refuseArgvs wraps err as a refusal of the given commands.
func refuseArgvs(reason refusalReason, argvs [][]string, err error) error {
	return &gateRefusal{reason: reason, argvs: argvs, err: err}
}

// refusalPayload is the trailer's JSON. Its field order is part of the format.
type refusalPayload struct {
	Version int        `json:"version"`
	Reason  string     `json:"reason"`
	Argv    []string   `json:"argv"`
	Argvs   [][]string `json:"argvs"`
}

// refusalTrailer is the only formatter of the trailer line. It formats a reason and the refused
// commands into the prefix and one line of JSON.
//
// argv is the first refused command and argvs holds every one, so argvs is never empty.
//
// The JSON never holds a newline, since the encoder escapes control characters and U+2028 and
// U+2029. Bytes that are not UTF-8 become U+FFFD.
func refusalTrailer(reason refusalReason, argvs [][]string) string {
	if len(argvs) == 0 {
		argvs = [][]string{{}}
	}

	clean := make([][]string, len(argvs))
	for i, argv := range argvs {
		clean[i] = append([]string{}, argv...)
	}

	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	// Encoding strings and ints cannot fail.
	_ = enc.Encode(refusalPayload{Version: refusalVersion, Reason: string(reason), Argv: clean[0], Argvs: clean})

	return refusalPrefix + strings.TrimSuffix(buf.String(), "\n")
}

// refusalText is the text of a refusal without its trailer, for callers that show a verdict and not
// a tool failure.
func refusalText(err error) string {
	var refusal *gateRefusal
	if errors.As(err, &refusal) {
		return strings.TrimSuffix(err.Error(), "\n"+refusalTrailer(refusal.reason, refusal.argvs))
	}

	return err.Error()
}

// asRefusal makes sure an error from the gate carries a trailer. An error with none is a path that
// has no code of its own, and it reports as internal.
func asRefusal(call approvalCall, err error) error {
	if err == nil {
		return nil
	}

	var refusal *gateRefusal
	if errors.As(err, &refusal) {
		return err
	}

	return refuse(reasonInternal, call, err)
}
