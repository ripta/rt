package approve

import "strings"

// schemaVerdict says who refuses a rules file.
type schemaVerdict int

const (
	// passes is a file the loader, the tests parser, and the schema all accept.
	passes schemaVerdict = iota

	// rejected is a file the loader and the schema refuse.
	rejected

	// rejectedTest is a file that loads, whose tests the parser and the schema refuse.
	rejectedTest

	// lintOnly is a file cg lint refuses and the schema accepts.
	lintOnly

	// stricter is a file cg lint accepts and the schema refuses.
	stricter
)

// schemaLoader is how far a case's file is loaded.
type schemaLoader int

const (
	loadParse schemaLoader = iota

	// loadGlobal adds the checks of the global file.
	loadGlobal

	// loadFull loads it as a project file, which compiles its sandboxes. go.sb compiles, broken.sb
	// does not, big.sb is over the size limit, and no other profile exists.
	loadFull
)

// schemaCase is one rules file. Rule names the lint-only or stricter rule the file falls under.
type schemaCase struct {
	Name    string
	YAML    string
	Verdict schemaVerdict
	Rule    string
	Err     error
	Loader  schemaLoader
}

const (
	ruleWrapper      = "a wrapper that runs a command in a way cg cannot check"
	ruleWrapperV3    = "a wrapper on a guarded program below version 3"
	ruleRegex        = "an invalid regular expression"
	ruleTilde        = "a ~user path that does not resolve"
	ruleNullEntry    = "a null entry before a rule"
	ruleDashToken    = "an allow rule whose first token is -0, or follows a null and starts with a dash"
	ruleAlias        = "an alias where cg needs the value written out"
	ruleAliasKey     = "an alias as a mapping key"
	ruleDuplicate    = "a duplicate key"
	ruleProfile      = "a profile that is null or has no value"
	ruleBlankTest    = "a cwd, sandbox, or shell in a test with no value"
	ruleDateParam    = "a date as a params value"
	ruleProxy        = "a proxy URL that has a scheme and a host and still does not parse"
	ruleMerge        = "a null, an inline mapping, or a second << under a << key, where cg refuses it"
	ruleNullName     = "a null as the name of a sandbox with a seatbelt block"
	ruleGlobalPath   = "a relative profile path in the global file"
	ruleUndefined    = "a sandbox name that no file defines"
	ruleBadProfile   = "a Seatbelt profile that cg cannot read or compile"
	ruleBigProfile   = "a Seatbelt profile and params too large to pass to sandbox-exec"
	ruleShellSyntax  = "a shell test that does not parse"
	ruleShellEmpty   = "a shell test that holds no command"
	ruleShellLong    = "a shell test over 4096 bytes but not over 4096 characters"
	ruleShellSandbox = "a test with sandbox whose shell string runs several commands"
	ruleAliases      = "aliases that contain themselves or expand too far"
	ruleBinaryParam  = "a !!binary params key that decodes to a name cg refuses"
	ruleNullParam    = "a null as a params key"

	ruleUnknownV1 = "an unknown key in a version 1 file"
	ruleSecondDoc = "a second document"
	ruleMergeV1   = "a merge key in a version 1 file"
	ruleBinary    = "a !!binary value"
)

// schemaCases lists the rules files that run through the schema, the loader, and the tests parser.
func schemaCases() []schemaCase {
	var cases []schemaCase

	for _, group := range [][]schemaCase{
		loadingCases, versionCases, unknownKeyCases, ruleCases, sandboxCases, testEntryCases,
		lintOnlyCases, stricterCases,
	} {
		cases = append(cases, group...)
	}

	return cases
}

const (
	v1 = "version: 1\n"
	v2 = "version: 2\n"
	v3 = "version: 3\n"

	// seatbeltOpen starts a version 2 file with one seatbelt block, for a case to close.
	seatbeltOpen = v2 + "sandboxes: {go: {seatbelt: {profile: go.sb, already_sandboxed: run, "

	oneTest = v1 + "tests:\n  - "
)

var loadingCases = []schemaCase{
	{Name: "a number as a token", YAML: v1 + "allow: [{prefix: [sleep, 5]}]\n"},
	{Name: "a boolean as a token", YAML: v1 + "allow: [{prefix: [x, true]}]\n"},
	{Name: "a null as a token", YAML: v1 + "allow: [{prefix: [x, ~]}]\n"},
	{Name: "a null as an allow rule's first token", YAML: v1 + "allow: [{prefix: [~, x]}]\n"},
	{Name: "an empty string as a first token", YAML: v1 + "allow: [{exact: [\"\"]}]\n"},
	{Name: "an empty token list", YAML: v1 + "allow: [{prefix: []}, {exact: []}]\n"},
	{Name: "a date and an infinity as tokens", YAML: v1 + "allow: [{prefix: [x, 2027-01-01, .inf, -.inf]}]\n"},
	{Name: "a dash as a later token", YAML: v1 + "allow: [{prefix: [ls, -l, -5]}]\n"},
	{Name: "a dash as a first token on deny and restrict", YAML: v1 + "deny: [{prefix: [-x]}]\nrestrict: [{exact: [-5]}]\n"},
	{Name: "a null mode", YAML: v1 + "mode: ~\n"},
	{Name: "an empty mode", YAML: v1 + "mode: \"\"\n"},
	{Name: "every mode", YAML: v1 + "mode: deny-all\n"},
	{Name: "null sections", YAML: v1 + "deny:\nallow:\nrestrict:\n"},
	{Name: "null rule values", YAML: v1 + "allow:\n  - exact:\n  - prefix: ~\n  - glob:\n  - regex:\n"},
	{Name: "a null rule entry", YAML: v1 + "allow: [~]\n"},
	{Name: "a null entry after a rule", YAML: v1 + "allow: [{prefix: [make]}, ~]\n"},
	{Name: "a numeric glob, regex, and message", YAML: v1 + "deny: [{glob: 5}, {regex: 5, message: 5}]\n"},
	{Name: "a null message", YAML: v1 + "deny: [{prefix: [rm], message: ~}]\n"},
	{Name: "as_basename as yes", YAML: v1 + "allow: [{glob: 'make*', as_basename: yes}]\n"},
	{Name: "as_basename as a quoted on", YAML: v1 + "allow: [{regex: make, as_basename: \"on\"}]\n"},
	{Name: "as_basename as y and null", YAML: v1 + "allow: [{glob: a, as_basename: y}, {glob: b, as_basename: ~}]\n"},
	{Name: "a null permit list", YAML: v1 + "allow: [{prefix: [make], permit_unsafe_envs: ~}]\n"},
	{Name: "an empty wrapper", YAML: v3 + "allow: [{wrapper: []}]\n"},
	{Name: "a wrapper rule", YAML: v1 + "allow: [{wrapper: [nice, -n, 19]}]\n"},
	{Name: "a guarded wrapper at version 3", YAML: v3 + "allow: [{wrapper: [direnv, exec, /foo/bar]}]\n"},
	{Name: "a duplicate key inside a test", YAML: oneTest + "{command: [make], expect: run, expect: maybe}\n"},
	{Name: "a token list by alias", YAML: v1 + "allow:\n  - prefix: &t [make]\n  - exact: *t\n"},
	{Name: "null sandboxes", YAML: v2 + "sandboxes:\n"},
	{Name: "null and empty definitions", YAML: v2 + "sandboxes: {a: ~, b: {}, c: {seatbelt: ~}}\n"},
	{Name: "a proxy with only a port", YAML: seatbeltOpen + "proxy: 'http://:8080'}}}\n"},
	{Name: "a proxy with an @ in its user", YAML: seatbeltOpen + "proxy: 'http://a@b:c@localhost:3128/x'}}}\n"},
	{Name: "a proxy with an IPv6 host", YAML: seatbeltOpen + "proxy: 'http://[::1]'}}}\n"},
	{Name: "a proxy with a query and no path", YAML: seatbeltOpen + "proxy: 'http://u@h?a=@'}}}\n"},
	{Name: "a valid seatbelt block", YAML: seatbeltOpen + "proxy: 'http://localhost:3128', params: {A: \"1\"}}}}\n"},
	{Name: "a null profile", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: ~, already_sandboxed: ask}}}\n"},
	{Name: "a definition and a block by alias", YAML: v2 + "sandboxes:\n  a: &d {seatbelt: &b {profile: go.sb, already_sandboxed: refuse}}\n  b: *d\n  c: {seatbelt: *b}\n"},
	{Name: "a merge under sandboxes", YAML: v2 + "tests:\n  - {command: [x], expect: run, env: &s {}}\nsandboxes:\n  <<: *s\n"},
	{Name: "an inline merge of nothing under sandboxes", YAML: v2 + "sandboxes:\n  <<: {}\n"},
	{Name: "a list of merged definitions", YAML: v2 + "sandboxes:\n  <<: [{go: {seatbelt: {profile: go.sb, already_sandboxed: run}}}, {vet: ~}]\n"},
	{Name: "a quoted << as a sandbox name", YAML: v2 + "allow: [{prefix: [go], sandbox: \"<<\"}]\nsandboxes: {\"<<\": {seatbelt: {profile: go.sb, already_sandboxed: run}}}\n", Loader: loadFull},
	{Name: "a quoted << as a null sandbox", YAML: v2 + "sandboxes: {\"<<\": ~}\n"},
	{Name: "a sandbox named by a rule", YAML: goSandboxYAML, Loader: loadFull},
	{Name: "a sandbox beside a permit", YAML: v2 + "allow: [{prefix: [go], sandbox: 5, permit_unsafe_envs: [PATH]}]\n"},
	{Name: "a DYLD permit with no sandbox", YAML: v2 + "allow: [{prefix: [go], permit_unsafe_envs: [DYLD_X]}]\n"},
	{Name: "an absolute profile path in the global file", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: /p.sb, already_sandboxed: run}}}\n", Loader: loadGlobal},
	{Name: "a full version 3 file", YAML: v3 + "mode: enforce\ndeny: [{prefix: [rm], message: no}]\nrestrict: [{glob: '*curl*'}]\nallow: [{prefix: [go], sandbox: go}]\nsandboxes: {go: {seatbelt: {profile: go.sb, already_sandboxed: run}}}\ntests:\n  - {command: [go, test], cwd: sub, env: {A: b}, expect: run, sandbox: go}\n", Loader: loadFull},
}

var versionCases = []schemaCase{
	{Name: "version 1.5", YAML: "version: 1.5\n"},
	{Name: "version 2.5", YAML: "version: 2.5\n"},
	{Name: "version 3.99", YAML: "version: 3.99\n"},
	{Name: "no version", YAML: "allow: []\n", Verdict: rejected, Err: ErrUnknownVersion},
	{Name: "a null version", YAML: "version:\n", Verdict: rejected, Err: ErrUnknownVersion},
	{Name: "a quoted version", YAML: "version: \"1\"\n", Verdict: rejected},
	{Name: "version 0", YAML: "version: 0\n", Verdict: rejected, Err: ErrUnknownVersion},
	{Name: "version 0.5", YAML: "version: 0.5\n", Verdict: rejected, Err: ErrUnknownVersion},
	{Name: "version 4", YAML: "version: 4\n", Verdict: rejected, Err: ErrUnknownVersion},
	{Name: "an empty file", YAML: "", Verdict: rejected, Err: ErrUnknownVersion},
	{Name: "a list as the file", YAML: "[]\n", Verdict: rejected},
}

var unknownKeyCases = []schemaCase{
	{Name: "a misspelled rule key at version 1", YAML: v1 + "deny: [{prefix: [rm], mesage: no}]\n", Verdict: stricter, Rule: ruleUnknownV1},
	{Name: "a misspelled rule key at version 2", YAML: v2 + "deny: [{prefix: [rm], mesage: no}]\n", Verdict: rejected},
	{Name: "a misspelled rule key at version 3", YAML: v3 + "deny: [{prefix: [rm], mesage: no}]\n", Verdict: rejected},
	{Name: "a misspelled root key at version 1", YAML: v1 + "alow: []\n", Verdict: stricter, Rule: ruleUnknownV1},
	{Name: "a misspelled root key at version 2", YAML: v2 + "alow: []\n", Verdict: rejected},
	{Name: "a misspelled root key at version 3", YAML: v3 + "alow: []\n", Verdict: rejected},
	{Name: "a schema key", YAML: v2 + "$schema: x\n", Verdict: rejected},
	{Name: "an unknown key in a definition", YAML: v2 + "sandboxes: {go: {bubblewrap: {}}}\n", Verdict: rejected},
	{Name: "an unknown key in a seatbelt block", YAML: seatbeltOpen + "proxie: x}}}\n", Verdict: rejected},
	{Name: "a merge key in a rule at version 2", YAML: v2 + "deny: [{<<: {prefix: [rm]}}]\n", Verdict: rejected},
}

var ruleCases = []schemaCase{
	{Name: "a rule with no kind", YAML: v1 + "deny: [{message: no}]\n", Verdict: rejected, Err: ErrNoRuleKind},
	{Name: "an empty rule", YAML: v1 + "allow: [{}]\n", Verdict: rejected, Err: ErrNoRuleKind},
	{Name: "a scalar as a rule", YAML: v1 + "allow: [make]\n", Verdict: rejected},
	{Name: "a rule with two kinds", YAML: v1 + "allow: [{prefix: [a], exact: [b]}]\n", Verdict: rejected, Err: ErrMultipleRuleKinds},
	{Name: "a message on an allow rule", YAML: v1 + "allow: [{prefix: [a], message: no}]\n", Verdict: rejected, Err: ErrMessageOnAllow},
	{Name: "a null message on an allow rule", YAML: v1 + "allow: [{prefix: [a], message: ~}]\n", Verdict: rejected, Err: ErrMessageOnAllow},
	{Name: "a dash first on exact", YAML: v1 + "allow: [{exact: [-x]}]\n", Verdict: rejected, Err: ErrDashFirstToken},
	{Name: "a dash first on prefix", YAML: v1 + "allow: [{prefix: [-x, y]}]\n", Verdict: rejected, Err: ErrDashFirstToken},
	{Name: "a dash first on wrapper", YAML: v1 + "allow: [{wrapper: [-x]}]\n", Verdict: rejected},
	{Name: "a negative number first on allow", YAML: v1 + "allow: [{prefix: [-5]}]\n", Verdict: rejected, Err: ErrDashFirstToken},
	{Name: "a negative infinity first on allow", YAML: v1 + "allow: [{prefix: [-.inf]}]\n", Verdict: rejected, Err: ErrDashFirstToken},
	{Name: "a wrapper on a deny rule", YAML: v1 + "deny: [{wrapper: [nice]}]\n", Verdict: rejected, Err: ErrWrapperNotOnAllow},
	{Name: "a wrapper on a restrict rule", YAML: v1 + "restrict: [{wrapper: [nice]}]\n", Verdict: rejected, Err: ErrWrapperNotOnAllow},
	{Name: "a permit on a deny rule", YAML: v1 + "deny: [{prefix: [a], permit_unsafe_envs: [PATH]}]\n", Verdict: rejected, Err: ErrPermitNotOnAllow},
	{Name: "a permit on a restrict rule", YAML: v1 + "restrict: [{prefix: [a], permit_unsafe_envs: [PATH]}]\n", Verdict: rejected, Err: ErrPermitNotOnAllow},
	{Name: "as_basename on exact", YAML: v1 + "allow: [{exact: [a], as_basename: true}]\n", Verdict: rejected, Err: ErrAsBasenameOnTokens},
	{Name: "as_basename on prefix", YAML: v1 + "deny: [{prefix: [a], as_basename: ~}]\n", Verdict: rejected, Err: ErrAsBasenameOnTokens},
	{Name: "as_basename on wrapper", YAML: v1 + "allow: [{wrapper: [nice], as_basename: false}]\n", Verdict: rejected, Err: ErrAsBasenameOnTokens},
	{Name: "as_basename as a number", YAML: v1 + "allow: [{glob: a, as_basename: 1}]\n", Verdict: rejected},
	{Name: "as_basename as a quoted true", YAML: v1 + "allow: [{glob: a, as_basename: \"true\"}]\n", Verdict: rejected},
	{Name: "an unknown mode", YAML: v1 + "mode: yolo\n", Verdict: rejected, Err: ErrUnknownMode},
	{Name: "a section as a mapping", YAML: v1 + "allow: {}\n", Verdict: rejected},
	{Name: "a section as a scalar", YAML: v1 + "deny: rm\n", Verdict: rejected},
	{Name: "a nested token list", YAML: v1 + "allow: [{prefix: [[a]]}]\n", Verdict: rejected},
	{Name: "a token list as a string", YAML: v1 + "allow: [{prefix: make}]\n", Verdict: rejected},
	{Name: "a list as a glob", YAML: v1 + "allow: [{glob: [a]}]\n", Verdict: rejected},
}

var sandboxCases = []schemaCase{
	{Name: "sandboxes at version 1", YAML: v1 + "sandboxes: {}\n", Verdict: rejected, Err: ErrSandboxNeedsV2},
	{Name: "null sandboxes at version 1", YAML: v1 + "sandboxes:\n", Verdict: rejected, Err: ErrSandboxNeedsV2},
	{Name: "sandbox at version 1", YAML: v1 + "allow: [{prefix: [go], sandbox: go}]\n", Verdict: rejected, Err: ErrSandboxNeedsV2},
	{Name: "sandbox at version 1.5", YAML: "version: 1.5\nallow: [{prefix: [go], sandbox: go}]\n", Verdict: rejected, Err: ErrSandboxNeedsV2},
	{Name: "sandboxes merged in at version 1", YAML: v1 + "<<: {sandboxes: {}}\n", Verdict: rejected, Err: ErrSandboxNeedsV2},
	{Name: "sandbox merged in at version 1", YAML: v1 + "allow: [{prefix: [go], <<: {sandbox: go}}]\n", Verdict: rejected, Err: ErrSandboxNeedsV2},
	{Name: "an empty sandbox on a rule", YAML: v2 + "allow: [{prefix: [go], sandbox: \"\"}]\n", Verdict: rejected, Err: ErrSandboxEmptyName},
	{Name: "a null sandbox on a rule", YAML: v2 + "allow: [{prefix: [go], sandbox: ~}]\n", Verdict: rejected, Err: ErrSandboxEmptyName},
	{Name: "sandbox on a wrapper rule", YAML: v2 + "allow: [{wrapper: [nice], sandbox: go}]\n", Verdict: rejected, Err: ErrSandboxNotOnPlain},
	{Name: "sandbox on a deny rule", YAML: v2 + "deny: [{prefix: [go], sandbox: go}]\n", Verdict: rejected, Err: ErrSandboxNotOnPlain},
	{Name: "sandbox beside a DYLD permit", YAML: v2 + "allow: [{prefix: [go], sandbox: go, permit_unsafe_envs: [PATH, DYLD_X]}]\n", Verdict: rejected, Err: ErrSandboxWithDYLD},
	{Name: "an empty sandbox name", YAML: v2 + "sandboxes: {\"\": {}}\n", Verdict: rejected},
	{Name: "a scalar merged into sandboxes", YAML: v2 + "sandboxes:\n  <<: 5\n", Verdict: rejected},
	{Name: "an invalid definition merged in", YAML: v2 + "sandboxes:\n  <<: [{go: {seatbelt: {profile: x}}}]\n", Verdict: rejected},
	{Name: "an overridden definition that is not a mapping", YAML: v2 + "sandboxes:\n  <<: [{go: 5}]\n  go: {}\n", Verdict: rejected},
	{Name: "a list as sandboxes", YAML: v2 + "sandboxes: []\n", Verdict: rejected},
	{Name: "a scalar as a definition", YAML: v2 + "sandboxes: {go: 5}\n", Verdict: rejected},
	{Name: "no profile", YAML: v2 + "sandboxes: {go: {seatbelt: {already_sandboxed: run}}}\n", Verdict: rejected},
	{Name: "an empty profile", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: \"\", already_sandboxed: run}}}\n", Verdict: rejected},
	{Name: "no already_sandboxed", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: go.sb}}}\n", Verdict: rejected},
	{Name: "a null already_sandboxed", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: go.sb, already_sandboxed: ~}}}\n", Verdict: rejected},
	{Name: "an unknown already_sandboxed", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: go.sb, already_sandboxed: maybe}}}\n", Verdict: rejected},
	{Name: "a null proxy", YAML: seatbeltOpen + "proxy: ~}}}\n", Verdict: rejected},
	{Name: "a proxy with no scheme", YAML: seatbeltOpen + "proxy: localhost:3128}}}\n", Verdict: rejected},
	{Name: "a proxy with only a user", YAML: seatbeltOpen + "proxy: 'http://user@/'}}}\n", Verdict: rejected},
	{Name: "a proxy with no host", YAML: seatbeltOpen + "proxy: 'http:///x'}}}\n", Verdict: rejected},
	{Name: "null params", YAML: seatbeltOpen + "params: ~}}}\n", Verdict: rejected},
	{Name: "params as a list", YAML: seatbeltOpen + "params: []}}}\n", Verdict: rejected},
	{Name: "HOME as a param", YAML: seatbeltOpen + "params: {HOME: /x}}}}\n", Verdict: rejected},
	{Name: "PROJECT_PATH as a param", YAML: seatbeltOpen + "params: {PROJECT_PATH: /x}}}}\n", Verdict: rejected},
	{Name: "a param key with an equals sign", YAML: seatbeltOpen + "params: {A=B: x}}}}\n", Verdict: rejected},
	{Name: "an empty param key", YAML: seatbeltOpen + "params: {\"\": x}}}}\n", Verdict: rejected},
	{Name: "a number as a param", YAML: seatbeltOpen + "params: {A: 1}}}}\n", Verdict: rejected},
	{Name: "a boolean as a param", YAML: seatbeltOpen + "params: {A: true}}}}\n", Verdict: rejected},
	{Name: "a null as a param", YAML: seatbeltOpen + "params: {A: ~}}}}\n", Verdict: rejected},
	{Name: "a merge in params", YAML: seatbeltOpen + "params: {<<: {A: \"1\"}}}}}\n", Verdict: rejected},
	{Name: "an invalid block by alias", YAML: v2 + "tests:\n  - {command: [x], expect: run, env: &b {profile: /p.sb, already_sandboxed: bogus}}\nsandboxes: {go: {seatbelt: *b}}\n", Verdict: rejected},
}

var testEntryCases = []schemaCase{
	{Name: "no tests entries", YAML: v1 + "tests: []\n"},
	{Name: "a null command argument", YAML: oneTest + "{command: [make, ~], expect: run}\n"},
	{Name: "numbers in a test", YAML: oneTest + "{command: [sleep, 5], cwd: 5, sandbox: 5, env: {A: 1, B: ~}, expect: run}\n"},
	{Name: "a shell test", YAML: oneTest + "{shell: make && make test, expect: prompt}\n"},
	{Name: "a shell test at the length limit", YAML: oneTest + "{shell: " + strings.Repeat("a", MaxShellTestBytes) + ", expect: run}\n"},
	{Name: "a null cwd, sandbox, and shell", YAML: oneTest + "{shell: ~, cwd: ~, sandbox: ~, expect: refuse}\n"},
	{Name: "a merge in env", YAML: oneTest + "{command: [make], env: {<<: {A: b}}, expect: run}\n"},
	{Name: "a sandbox test of one shell command", YAML: oneTest + "{shell: make, sandbox: go, expect: run}\n"},

	{Name: "tests with no value", YAML: v1 + "tests:\n", Verdict: rejectedTest},
	{Name: "a null tests", YAML: v1 + "tests: ~\n", Verdict: rejectedTest},
	{Name: "a number as tests", YAML: v1 + "tests: 5\n", Verdict: rejectedTest},
	{Name: "a mapping as tests", YAML: v1 + "tests: {}\n", Verdict: rejectedTest},
	{Name: "a null test entry", YAML: oneTest + "~\n", Verdict: rejectedTest},
	{Name: "a scalar test entry", YAML: oneTest + "make\n", Verdict: rejectedTest},
	{Name: "an unknown key in a test", YAML: oneTest + "{command: [make], expect: run, note: x}\n", Verdict: rejectedTest},
	{Name: "a merge in a test entry", YAML: oneTest + "{<<: {command: [make]}, expect: run}\n", Verdict: rejectedTest},
	{Name: "both command and shell", YAML: oneTest + "{command: [make], shell: make, expect: run}\n", Verdict: rejectedTest},
	{Name: "neither command nor shell", YAML: oneTest + "{expect: run}\n", Verdict: rejectedTest},
	{Name: "no expect", YAML: oneTest + "{command: [make]}\n", Verdict: rejectedTest},
	{Name: "an unknown expect", YAML: oneTest + "{command: [make], expect: maybe}\n", Verdict: rejectedTest},
	{Name: "a blank command", YAML: v1 + "tests:\n  - command:\n    expect: run\n", Verdict: rejectedTest},
	{Name: "a blank expect", YAML: v1 + "tests:\n  - command: [make]\n    expect:\n", Verdict: rejectedTest},
	{Name: "a blank env", YAML: v1 + "tests:\n  - command: [make]\n    env:\n    expect: run\n", Verdict: rejectedTest},
	{Name: "a command as a string", YAML: oneTest + "{command: make, expect: run}\n", Verdict: rejectedTest},
	{Name: "an empty command", YAML: oneTest + "{command: [], expect: run}\n", Verdict: rejectedTest},
	{Name: "a command of nulls", YAML: oneTest + "{command: [~], expect: run}\n", Verdict: rejectedTest},
	{Name: "an empty command argument", YAML: oneTest + "{command: [make, \"\"], expect: run}\n", Verdict: rejectedTest},
	{Name: "an empty shell", YAML: oneTest + "{shell: \"\", expect: run}\n", Verdict: rejectedTest},
	{Name: "a list as a shell", YAML: oneTest + "{shell: [make], expect: run}\n", Verdict: rejectedTest},
	{Name: "a shell over the limit", YAML: oneTest + "{shell: " + strings.Repeat("a", MaxShellTestBytes+1) + ", expect: run}\n", Verdict: rejectedTest},
	{Name: "an empty cwd", YAML: oneTest + "{command: [make], cwd: \"\", expect: run}\n", Verdict: rejectedTest},
	{Name: "an empty sandbox in a test", YAML: oneTest + "{command: [make], sandbox: \"\", expect: run}\n", Verdict: rejectedTest},
	{Name: "env as a list", YAML: oneTest + "{command: [make], env: [A], expect: run}\n", Verdict: rejectedTest},
	{Name: "a nested env value", YAML: oneTest + "{command: [make], env: {A: [b]}, expect: run}\n", Verdict: rejectedTest},
}

// An alias that contains itself falls under ruleAliases and has no case, since JSON has no cycle and
// so there is no document to validate.
var lintOnlyCases = []schemaCase{
	{Name: "a rejected wrapper", YAML: v3 + "allow: [{wrapper: [ssh]}]\n", Verdict: lintOnly, Rule: ruleWrapper, Err: ErrWrapperRejected},
	{Name: "a guarded wrapper at version 2", YAML: v2 + "allow: [{wrapper: [direnv, exec, /foo/bar]}]\n", Verdict: lintOnly, Rule: ruleWrapperV3, Err: ErrWrapperNeedsV3},
	{Name: "an invalid regex", YAML: v1 + "deny: [{regex: '('}]\n", Verdict: lintOnly, Rule: ruleRegex},
	{Name: "an unresolvable user", YAML: v1 + "deny: [{prefix: [~no-such-user-for-cg/bin/x]}]\n", Verdict: lintOnly, Rule: ruleTilde},
	{Name: "a null before a rule", YAML: v1 + "allow: [~, {prefix: [make]}]\n", Verdict: lintOnly, Rule: ruleNullEntry, Err: ErrNoRuleKind},
	{Name: "a dash after a null", YAML: v1 + "allow: [{prefix: [~, -x]}]\n", Verdict: lintOnly, Rule: ruleDashToken, Err: ErrDashFirstToken},
	{Name: "a negative zero", YAML: v1 + "allow: [{prefix: [-0]}]\n", Verdict: lintOnly, Rule: ruleDashToken, Err: ErrDashFirstToken},

	{Name: "an alias as a rule", YAML: v1 + "deny: [&r {prefix: [rm]}]\nrestrict: [*r]\n", Verdict: lintOnly, Rule: ruleAlias, Err: ErrNoRuleKind},
	{Name: "an alias as a section", YAML: v1 + "deny: &s [{prefix: [rm]}]\nrestrict: *s\n", Verdict: lintOnly, Rule: ruleAlias, Err: ErrNoRuleKind},
	{Name: "an alias as tests", YAML: v1 + "deny: &s []\ntests: *s\n", Verdict: lintOnly, Rule: ruleAlias},
	{Name: "an alias as a test entry", YAML: v1 + "tests:\n  - &e {command: [make], expect: run}\n  - *e\n", Verdict: lintOnly, Rule: ruleAlias},
	{Name: "an alias as a command", YAML: v1 + "tests:\n  - {command: &c [make], expect: run}\n  - {command: *c, expect: run}\n", Verdict: lintOnly, Rule: ruleAlias},
	{Name: "an alias as a cwd", YAML: v1 + "tests:\n  - {command: [make], cwd: &d sub, expect: run}\n  - {command: [make], cwd: *d, expect: run}\n", Verdict: lintOnly, Rule: ruleAlias},
	{Name: "an alias as a profile", YAML: v2 + "sandboxes:\n  a: {seatbelt: {profile: &p go.sb, already_sandboxed: run}}\n  b: {seatbelt: {profile: *p, already_sandboxed: run}}\n", Verdict: lintOnly, Rule: ruleAlias},
	{Name: "an alias as a proxy", YAML: v2 + "sandboxes:\n  a: {seatbelt: {profile: go.sb, already_sandboxed: run, proxy: &p 'http://x:1'}}\n  b: {seatbelt: {profile: go.sb, already_sandboxed: run, proxy: *p}}\n", Verdict: lintOnly, Rule: ruleAlias},
	{Name: "an alias as params", YAML: v2 + "sandboxes:\n  a: {seatbelt: {profile: go.sb, already_sandboxed: run, params: &p {}}}\n  b: {seatbelt: {profile: go.sb, already_sandboxed: run, params: *p}}\n", Verdict: lintOnly, Rule: ruleAlias},
	{Name: "an alias as a params value", YAML: seatbeltOpen + "params: {A: &v \"1\", B: *v}}}}\n", Verdict: lintOnly, Rule: ruleAlias},
	{Name: "an alias as a rule key", YAML: v1 + "deny: [{prefix: [a], message: &k prefix}]\nallow: [{*k : [make]}]\n", Verdict: lintOnly, Rule: ruleAliasKey},
	{Name: "an alias as a root key", YAML: v2 + "tests:\n  - {command: [x], expect: run, env: {A: &k mode}}\n*k : enforce\n", Verdict: lintOnly, Rule: ruleAliasKey},

	{Name: "a duplicate key", YAML: v1 + "mode: enforce\nmode: enforce\n", Verdict: lintOnly, Rule: ruleDuplicate},
	{Name: "a duplicate env key", YAML: oneTest + "{command: [make], env: {A: a, A: b}, expect: run}\n", Verdict: lintOnly, Rule: ruleDuplicate},
	{Name: "a blank profile", YAML: v2 + "sandboxes:\n  go:\n    seatbelt:\n      profile:\n      already_sandboxed: run\n", Verdict: lintOnly, Rule: ruleProfile},
	{Name: "a null profile in a loaded file", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: ~, already_sandboxed: run}}}\n", Verdict: lintOnly, Rule: ruleProfile, Loader: loadFull},
	{Name: "a blank cwd", YAML: v1 + "tests:\n  - command: [make]\n    cwd:\n    expect: run\n", Verdict: lintOnly, Rule: ruleBlankTest},
	{Name: "a blank sandbox in a test", YAML: v1 + "tests:\n  - command: [make]\n    sandbox:\n    expect: run\n", Verdict: lintOnly, Rule: ruleBlankTest},
	{Name: "a blank shell", YAML: v1 + "tests:\n  - shell:\n    expect: run\n", Verdict: lintOnly, Rule: ruleBlankTest},
	{Name: "a reserved param in binary", YAML: seatbeltOpen + "params: {!!binary UFJPSkVDVF9QQVRI: /x}}}}\n", Verdict: lintOnly, Rule: ruleBinaryParam},
	{Name: "a binary param key with an equals sign", YAML: seatbeltOpen + "params: {!!binary QT1C: /x}}}}\n", Verdict: lintOnly, Rule: ruleBinaryParam},
	{Name: "a binary param key that is empty", YAML: seatbeltOpen + "params: {!!binary \" \": /x}}}}\n", Verdict: lintOnly, Rule: ruleBinaryParam},
	{Name: "a date as a param", YAML: seatbeltOpen + "params: {A: 2027-01-01}}}}\n", Verdict: lintOnly, Rule: ruleDateParam},
	{Name: "a proxy with a port that is not a number", YAML: seatbeltOpen + "proxy: 'http://h:abc'}}}\n", Verdict: lintOnly, Rule: ruleProxy},
	{Name: "a null merged into sandboxes", YAML: v2 + "sandboxes:\n  <<: ~\n", Verdict: lintOnly, Rule: ruleMerge},
	{Name: "an inline mapping merged into sandboxes", YAML: v2 + "sandboxes:\n  <<: {go: {}}\n", Verdict: lintOnly, Rule: ruleMerge},
	{Name: "a scalar merged inside a merge", YAML: v2 + "sandboxes:\n  <<: [{<<: 5}]\n", Verdict: lintOnly, Rule: ruleMerge},
	{Name: "a scalar merged into env", YAML: oneTest + "{command: [make], env: {<<: 5}, expect: run}\n", Verdict: lintOnly, Rule: ruleMerge},
	{Name: "an unknown key under a quoted << name", YAML: v2 + "sandboxes: {\"<<\": {bubblewrap: {}}}\n", Verdict: lintOnly, Rule: ruleMerge},
	{Name: "a null sandbox name", YAML: v2 + "sandboxes: {~: {seatbelt: {profile: go.sb, already_sandboxed: run}}}\n", Verdict: lintOnly, Rule: ruleNullName},
	{Name: "a relative profile in the global file", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: p.sb, already_sandboxed: run}}}\n", Verdict: lintOnly, Rule: ruleGlobalPath, Loader: loadGlobal},
	{Name: "an undefined sandbox", YAML: v2 + "allow: [{prefix: [go], sandbox: nope}]\n", Verdict: lintOnly, Rule: ruleUndefined, Loader: loadFull},
	{Name: "a profile that does not compile", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: broken.sb, already_sandboxed: run}}}\n", Verdict: lintOnly, Rule: ruleBadProfile, Loader: loadFull},
	{Name: "a profile that does not exist", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: absent.sb, already_sandboxed: run}}}\n", Verdict: lintOnly, Rule: ruleBadProfile, Loader: loadFull},
	{Name: "a profile over the size limit", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: big.sb, already_sandboxed: run}}}\n", Verdict: lintOnly, Rule: ruleBigProfile, Loader: loadFull},
	{Name: "aliases that expand too far", YAML: v1 + "allow:\n  - prefix: &t [" + strings.Repeat("x, ", 999) + "x]\n" + strings.Repeat("  - prefix: *t\n", 200), Verdict: lintOnly, Rule: ruleAliases},
	{Name: "a shell test that does not parse", YAML: oneTest + "{shell: 'echo (', expect: run}\n", Verdict: lintOnly, Rule: ruleShellSyntax},
	{Name: "a shell test of a comment", YAML: oneTest + "{shell: '# nothing', expect: run}\n", Verdict: lintOnly, Rule: ruleShellEmpty},
	{Name: "a shell over the limit in bytes", YAML: oneTest + "{shell: echo " + strings.Repeat("é", MaxShellTestBytes/2) + ", expect: run}\n", Verdict: lintOnly, Rule: ruleShellLong},
	{Name: "a sandbox test of two shell commands", YAML: oneTest + "{shell: make; make, sandbox: go, expect: run}\n", Verdict: lintOnly, Rule: ruleShellSandbox},
	{Name: "a tilde as a param key", YAML: seatbeltOpen + "params: {~: \"1\"}}}}\n", Verdict: lintOnly, Rule: ruleNullParam},
	{Name: "a null as a param key", YAML: seatbeltOpen + "params: {null: \"1\"}}}}\n", Verdict: lintOnly, Rule: ruleNullParam},
}

var stricterCases = []schemaCase{
	{Name: "a second document with no version", YAML: v1 + "---\nallow: []\n", Verdict: stricter, Rule: ruleSecondDoc},
	{Name: "a version 1 merge key", YAML: v1 + "allow: [{prefix: [make], <<: {message: x}}]\n", Verdict: stricter, Rule: ruleMergeV1},
	{Name: "a binary value", YAML: v2 + "sandboxes: {go: {seatbelt: {profile: go.sb, already_sandboxed: !!binary cnVu}}}\n", Verdict: stricter, Rule: ruleBinary},
}
