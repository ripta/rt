package approve

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// A wrapper rule is linted by shape. A program on the list below does not re-execute its arguments
// as an argv under every spelling, so a rule that names it is accepted only when the rule's own
// tokens pin a spelling that does. A program not on the list is not judged.
//
// The list is a backstop. It reads the words of the rule, so a flag in the middle, such as
// `sudo -u bob -s` or `docker -H host exec`, evades it, and so does an abbreviated subcommand.

var (
	// ErrWrapperRejected marks a wrapper rule whose shape the linter rejects.
	ErrWrapperRejected = errors.New("is rejected")
	// ErrWrapperNeedsV3 marks a wrapper rule on a guarded program in a file below version 3.
	ErrWrapperNeedsV3 = errors.New("names a guarded program, which needs version: 3")
)

// guardedVersion is the first rules file version that may hold a wrapper rule on a guarded program.
const guardedVersion = 3

// wrapperEntry is one listed program, or one subcommand or flag of a program.
type wrapperEntry struct {
	// words is the program name, then the subcommand words or the flag.
	words []string

	// reason completes a sentence that starts with words.
	reason string

	// usage is the accepted shape, spelled with the entry's own words. It is empty for an entry that
	// accepts none.
	usage string

	// shape reads the rule's tokens after words. It returns how many of them belong to the shape.
	shape func(rest []string) (int, bool)
}

// name joins the entry's words, as a message spells them.
func (e *wrapperEntry) name() string { return strings.Join(e.words, " ") }

// flagHeaded reports whether the entry pins a flag, not a subcommand, after the program.
func (e *wrapperEntry) flagHeaded() bool {
	return len(e.words) > 1 && strings.HasPrefix(e.words[1], "-")
}

var wrapperEntries = buildWrapperEntries()

// guardedPrograms are the programs a wrapper rule may name only in a version 3 file, and whose
// wrapper chains permit no environment override the deciding rules do not list. A program listed
// only for one of its flags, such as sudo, is not guarded.
var guardedPrograms = guardedFrom(wrapperEntries)

// remotePrograms run their arguments somewhere a local sandbox does not reach: in a container, in a
// pod, or under an already running tmux server.
var remotePrograms = []string{"docker", "docker-compose", "podman", "kubectl", "tmux"}

func buildWrapperEntries() []wrapperEntry {
	var entries []wrapperEntry
	add := func(reason string, usage usageFunc, shape func([]string) (int, bool), words ...[]string) {
		for _, w := range words {
			entry := wrapperEntry{words: w, reason: reason, shape: shape}
			if usage != nil {
				entry.usage = usage(strings.Join(w, ", "))
			}
			entries = append(entries, entry)
		}
	}
	never := func(reason string, words ...[]string) { add(reason, nil, nil, words...) }

	never("runs its command through a shell on another host", []string{"ssh"})
	never("runs its arguments through a shell", []string{"su"}, []string{"sudo", "-s"}, []string{"sudo", "-i"},
		[]string{"flock", "-c"}, []string{"nix-shell", "--run"}, []string{"entr", "-s"}, []string{"parallel"})
	never("takes a command string on Linux and an argv on macOS", []string{"script"})
	never("runs a command string given to -e through a shell when it is one argument", []string{"xterm", "-e"})
	never("is a shell, which reads its arguments as script text", []string{"fish"}, []string{"dash"},
		[]string{"ksh"}, []string{"csh"}, []string{"tcsh"})
	never("runs a Pipfile script of the same name instead of the command", []string{"pipenv", "run"})

	add("runs its command through sh -c without -x", shaped("-x", ""), shapeFlag("-x"), []string{"watch"})

	add("runs a command only after a directory", shaped("DIR", ""), shapeOneToken, []string{"direnv", "exec"})

	add("reads options before the container, so the rule must name the container",
		shaped("CONTAINER", ", with any options written --name=value before CONTAINER"),
		shapeTarget, []string{"docker", "exec"}, []string{"docker", "container", "exec"},
		[]string{"podman", "exec"}, []string{"podman", "container", "exec"})
	add("reads options before the service, so the rule must name the service",
		shaped("SERVICE", ", with any options written --name=value before SERVICE"),
		shapeTarget, []string{"docker", "compose", "exec"}, []string{"docker-compose", "exec"})

	add("reads options before the new root, so the rule must name the root",
		shaped("NEWROOT", ", with any options written --name=value before NEWROOT"), shapeTarget, []string{"chroot"})

	add("needs -- after the pod to end its own flags", shaped("POD, --", ""), shapeKubectlExec,
		[]string{"kubectl", "exec"})

	add("runs the image's entrypoint, which reads the arguments instead of running them",
		shaped("--entrypoint=, IMAGE", ", with any other options written --name=value"), shapeRun,
		[]string{"docker", "run"}, []string{"docker", "container", "run"},
		[]string{"podman", "run"}, []string{"podman", "container", "run"})

	add("reads a package spec instead of a command without --package=", shaped("--package=PKG", ""), shapeNpx,
		[]string{"npx"})
	add("reads a package spec instead of a command without --package= and --", shaped("--package=PKG, --", ""),
		shapeNpmExec, []string{"npm", "exec"}, []string{"npm", "x"})

	add("reads options until --, so the rule must end its flags there",
		shaped("FLAGS, --", ", with each flag's value attached to it"), shapeTmux,
		[]string{"tmux", "new-session"}, []string{"tmux", "new"})

	add("reads an optional value only when it is attached, so the rule must end its options with --",
		shaped("--target=PID, ..., --", ", with long options only"), shapeNsenter, []string{"nsenter"})

	add("runs a command string through a shell with -c, and reads tool names until --",
		shaped("--", ", with any tools and --name=value options before --"), shapeMise,
		[]string{"mise", "exec"}, []string{"mise", "x"})

	add("starts an interactive shell without -c", func(words string) string {
		return "[" + words + ", -c] or [" + words + ", INSTALLABLE, --command]"
	}, shapeNixDevelop, []string{"nix", "develop"})

	return entries
}

// usageFunc spells an accepted shape for one spelling of an entry's words.
type usageFunc func(words string) string

// shaped is the usage of a shape that is the entry's words and then rest, with a note after it.
func shaped(rest, note string) usageFunc {
	return func(words string) string { return "[" + words + ", " + rest + "]" + note }
}

func guardedFrom(entries []wrapperEntry) []string {
	var out []string
	for i := range entries {
		if !entries[i].flagHeaded() && !slices.Contains(out, entries[i].words[0]) {
			out = append(out, entries[i].words[0])
		}
	}

	return out
}

// longOption reports whether a token is a --name=value option.
func longOption(token string) bool {
	name, _, found := strings.Cut(token, "=")

	return found && len(name) > 2 && strings.HasPrefix(name, "--")
}

// countOptions counts the leading --name=value tokens.
func countOptions(tokens []string) int {
	n := 0
	for n < len(tokens) && longOption(tokens[n]) {
		n++
	}

	return n
}

// tokenAt reports whether the token at i is want.
func tokenAt(tokens []string, i int, want string) bool { return i < len(tokens) && tokens[i] == want }

// positionalAt reports whether there is a token at i that is not an option.
func positionalAt(tokens []string, i int) bool {
	return i < len(tokens) && !strings.HasPrefix(tokens[i], "-")
}

func shapeFlag(flag string) func([]string) (int, bool) {
	return func(rest []string) (int, bool) { return 1, tokenAt(rest, 0, flag) }
}

func shapeOneToken(rest []string) (int, bool) { return 1, len(rest) > 0 }

func shapeTarget(rest []string) (int, bool) {
	n := countOptions(rest)

	return n + 1, positionalAt(rest, n)
}

func shapeKubectlExec(rest []string) (int, bool) {
	n, ok := shapeTarget(rest)

	return n + 1, ok && tokenAt(rest, n, "--")
}

func shapeRun(rest []string) (int, bool) {
	cleared := false
	for _, token := range rest[:countOptions(rest)] {
		value, found := strings.CutPrefix(token, "--entrypoint=")
		if !found {
			continue
		}
		if value != "" {
			return 0, false
		}
		cleared = true
	}

	n, ok := shapeTarget(rest)

	return n, ok && cleared
}

// countPackages counts the leading --package=PKG tokens.
func countPackages(tokens []string) int {
	n := 0
	for n < len(tokens) {
		value, found := strings.CutPrefix(tokens[n], "--package=")
		if !found || value == "" {
			break
		}
		n++
	}

	return n
}

func shapeNpx(rest []string) (int, bool) {
	n := countPackages(rest)

	return n, n > 0
}

func shapeNpmExec(rest []string) (int, bool) {
	n := countPackages(rest)

	return n + 1, n > 0 && tokenAt(rest, n, "--")
}

func shapeTmux(rest []string) (int, bool) {
	for i, token := range rest {
		switch {
		case token == "--":
			return i + 1, true
		case !strings.HasPrefix(token, "-"):
			return 0, false
		}
	}

	return 0, false
}

func shapeNsenter(rest []string) (int, bool) {
	valued := false
	for i, token := range rest {
		switch {
		case token == "--":
			return i + 1, valued
		case !strings.HasPrefix(token, "--"):
			return 0, false
		}
		valued = valued || longOption(token)
	}

	return 0, false
}

func shapeMise(rest []string) (int, bool) {
	for i, token := range rest {
		switch {
		case token == "--":
			return i + 1, true
		case strings.HasPrefix(token, "--command="):
			return 0, false
		case strings.HasPrefix(token, "-") && !longOption(token):
			return 0, false
		}
	}

	return 0, false
}

func shapeNixDevelop(rest []string) (int, bool) {
	n := 0
	if positionalAt(rest, 0) {
		n = 1
	}

	return n + 1, tokenAt(rest, n, "-c") || tokenAt(rest, n, "--command")
}

// programNames are the names the program at one position of a rule may run as: the invoked
// basename first, then the basenames of the files it resolves to.
type programNames []string

// textNames reads the name at a position from a rule's own tokens, which is all a load can know.
func textNames(tokens []string) func(int) programNames {
	return func(i int) programNames { return programNames{filepath.Base(tokens[i])} }
}

// ruleNames reads the name of every token from its text.
func ruleNames(tokens []string) []programNames {
	out := make([]programNames, len(tokens))
	for i := range tokens {
		out[i] = textNames(tokens)(i)
	}

	return out
}

// named reports whether any name at any position is one of programs, and returns the first. A
// token that starts with '-' after the first is never a program.
func named(tokens []string, names []programNames, programs []string) (string, bool) {
	name, _, ok := namedAt(tokens, names, programs)

	return name, ok
}

// namedAt is named, and also returns the position of the name.
func namedAt(tokens []string, names []programNames, programs []string) (string, int, bool) {
	for i := range names {
		if i > 0 && strings.HasPrefix(tokens[i], "-") {
			continue
		}

		for _, name := range names[i] {
			if slices.Contains(programs, name) {
				return name, i, true
			}
		}
	}

	return "", 0, false
}

// guardedWhy says which guarded program the tokens run, or "" for none. A program that counts by
// the file it resolves to, such as a shim, is named with both, since its own name explains nothing.
func guardedWhy(tokens []string, names []programNames) string {
	name, i, ok := namedAt(tokens, names, guardedPrograms)
	switch {
	case !ok:
		return ""
	case name != names[i][0]:
		return fmt.Sprintf("%s resolves to %s, a guarded program", plainText(names[i][0]), name)
	}

	return name + " is a guarded program"
}

// entryMatch is one entry read against the rule's tokens at a position.
type entryMatch struct {
	entry *wrapperEntry

	// end is the index of the first token after the entry's words.
	end int

	// partial marks a rule that ran out of tokens part way through the entry's words.
	partial bool
}

// matchEntry reads the entry's words from tokens[i:], with name as the program at i. --name=value
// options may come before each subcommand word. They may not before a flag.
func matchEntry(entry *wrapperEntry, tokens []string, i int, name string) (entryMatch, bool) {
	if entry.words[0] != name {
		return entryMatch{}, false
	}

	at := i + 1
	for _, word := range entry.words[1:] {
		if !entry.flagHeaded() {
			at += countOptions(tokens[at:])
		}
		if at >= len(tokens) {
			// A rule that stops before a flag cannot take it from the command, since an inner
			// command that starts with '-' never peels.
			if entry.flagHeaded() {
				return entryMatch{}, false
			}

			return entryMatch{entry: entry, end: at, partial: true}, true
		}
		if tokens[at] != word {
			return entryMatch{}, false
		}
		at++
	}

	return entryMatch{entry: entry, end: at}, true
}

// entryAt picks the entry for position i. The invoked name picks it when it is listed, and a name
// the program resolves to does only when the invoked name is not. A whole entry wins over a partial
// one, and a longer one over a shorter.
func entryAt(tokens []string, i int, names programNames) (entryMatch, bool) {
	for _, name := range names {
		var best entryMatch
		var found bool

		for j := range wrapperEntries {
			m, ok := matchEntry(&wrapperEntries[j], tokens, i, name)
			if !ok {
				continue
			}
			if !found || (best.partial && !m.partial) || (best.partial == m.partial && m.end > best.end) {
				best, found = m, true
			}
		}

		if found {
			return best, true
		}
	}

	return entryMatch{}, false
}

// lintWrapper judges a wrapper rule's tokens, and returns why it is rejected, or "" when it is not.
// names holds the program names at each position.
func lintWrapper(tokens []string, names []programNames) string {
	why, _ := readRule(tokens, func(i int) programNames { return names[i] })

	return why
}

// readRule walks a wrapper rule's tokens. It returns why the rule is rejected, or "", and the program
// names at each position that may be a program. nameAt is asked only for those positions.
//
// A '-' token after the first is no program, and neither is a token that an accepted entry consumes:
// its subcommand words and its shape's operands, such as a directory or a container. Those keep a nil
// entry, so no guard reads them. A rejected rule has every token from the fault on read.
//
// An entry is read at every position, so a listed program behind another wrapper is judged too. A
// rule that stops part way through an entry, such as [docker], would let the rest of the entry come
// from the command. That is rejected at the head of the rule and after a complete shape. In the
// middle of a rule only a whole entry counts, so [sudo, -g, docker] is not judged.
func readRule(tokens []string, nameAt func(int) programNames) (string, []programNames) {
	boundary, afterShape := true, false
	names := make([]programNames, len(tokens))

	// reading fills the names from i on, for a rule that is already rejected.
	reading := func(i int, why string) (string, []programNames) {
		for ; i < len(tokens); i++ {
			if names[i] == nil && (i == 0 || !strings.HasPrefix(tokens[i], "-")) {
				names[i] = nameAt(i)
			}
		}

		return why, names
	}

	for i := 0; i < len(tokens); {
		if i > 0 && strings.HasPrefix(tokens[i], "-") {
			if afterShape {
				return reading(i, fmt.Sprintf("%s follows a complete shape, so the wrapper reads it as its own option",
					plainText(tokens[i])))
			}
			boundary = false
			i++
			continue
		}

		names[i] = nameAt(i)
		m, ok := entryAt(tokens, i, names[i])

		// A rejection that follows from the file a program resolves to says so.
		reject := func() string {
			if invoked := names[i][0]; m.entry.words[0] != invoked {
				return fmt.Sprintf("%s resolves to %s. %s", plainText(invoked), m.entry.words[0], rejection(m.entry))
			}

			return rejection(m.entry)
		}

		switch {
		case ok && !m.partial:
			if m.entry.shape == nil {
				return reading(i, reject())
			}
			n, fits := m.entry.shape(tokens[m.end:])
			if !fits {
				return reading(i, reject())
			}
			i = m.end + n
			boundary, afterShape = true, true

		case ok && boundary:
			return reading(i, fmt.Sprintf("the rule stops partway through an entry such as %s, so the command would "+
				"supply the rest. %s", m.entry.name(), reject()))

		default:
			boundary, afterShape = false, false
			i++
		}
	}

	return "", names
}

// rejection says why an entry's program is rejected, and what would be accepted.
func rejection(entry *wrapperEntry) string {
	if entry.usage == "" {
		return fmt.Sprintf("%s %s. No wrapper rule on it is accepted, so use an exact rule", entry.name(), entry.reason)
	}

	return fmt.Sprintf("%s %s. The accepted shape is %s", entry.name(), entry.reason, entry.usage)
}

// guardedWrapper reports whether a wrapper rule names a guarded program.
func guardedWrapper(rule *Rule) bool {
	if rule.kind != KindWrapper {
		return false
	}

	_, names := readRule(rule.Wrapper, textNames(rule.Wrapper))
	_, ok := named(rule.Wrapper, names, guardedPrograms)

	return ok
}

// lintLoadedRule judges a wrapper rule as a file states it. It collects the shape error and the
// version error, so one load reports both.
func lintLoadedRule(rule *Rule, version int, line int) error {
	tokens := rule.Wrapper
	if len(tokens) == 0 {
		return nil
	}

	why, names := readRule(tokens, textNames(tokens))
	label := labelRule(rule)

	var errs []error
	if why != "" {
		by := ""
		if strings.ContainsRune(tokens[0], filepath.Separator) {
			by = " A path is judged by the name of its file."
		}
		errs = append(errs, fmt.Errorf("line %d: %s %w: %s.%s Removing it also removes how deny rules reach "+
			"through it", line, label, ErrWrapperRejected, why, by))
	}
	if program, ok := named(tokens, names, guardedPrograms); ok && version < guardedVersion {
		errs = append(errs, fmt.Errorf("line %d: %s (%s) %w", line, label, program, ErrWrapperNeedsV3))
	}

	return errors.Join(errs...)
}

// wrapperFault is why a wrapper rule that matched a command does not peel it.
type wrapperFault struct {
	reason SkipReason
	detail string
}

// judgePeel checks a matching wrapper rule against the programs the command actually runs. argv is
// the layer's whole argv, tokens of which the rule peels. why and names are readRule's answer for
// those tokens.
func judgePeel(rule *Rule, argv []string, why string, names []programNames) (wrapperFault, bool) {
	tokens := argv[:len(names)]

	if why != "" {
		return wrapperFault{reason: SkipContract, detail: why}, true
	}

	if program, ok := named(tokens, names, guardedPrograms); ok && rule.version < guardedVersion {
		return wrapperFault{reason: SkipVersion, detail: program + " " + ErrWrapperNeedsV3.Error()}, true
	}

	if _, ok := named(tokens, names, []string{"tmux"}); ok {
		if why := tmuxSplits(argv[1:]); why != "" {
			return wrapperFault{reason: SkipRereads, detail: why}, true
		}
	}

	return wrapperFault{}, false
}

// tmuxSplits says why tmux would run args as more than one command, or "".
//
// tmux splits its own command line at an argument that ends in an unescaped ';', and runs what
// follows as another tmux command. The last argument has nothing after it. A command given as one
// argument goes through a shell, and cg deliberately adds no check for that.
func tmuxSplits(args []string) string {
	for i := 0; i < len(args)-1; i++ {
		if strings.HasSuffix(args[i], ";") && !strings.HasSuffix(args[i], `\;`) {
			return fmt.Sprintf("tmux reads the argument %q as the end of its command", args[i])
		}
	}

	return ""
}
