package approve

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type shapeTest struct {
	rule     string
	rejected bool
}

// shapeTests holds, for every listed program, a rejected spelling and, where it has a shape, an
// accepted one. Rule tokens are written space separated.
var shapeTests = []shapeTest{
	{rule: "ssh", rejected: true},
	{rule: "ssh host", rejected: true},
	{rule: "su", rejected: true},
	{rule: "su root -c", rejected: true},
	{rule: "sudo -s", rejected: true},
	{rule: "sudo -i", rejected: true},
	{rule: "sudo"},
	{rule: "sudo -u bob"},
	{rule: "sudo -g docker"},
	{rule: "sudo -u ssh", rejected: true},
	{rule: "sudo --user=ssh"},
	{rule: "flock -c", rejected: true},
	{rule: "flock /tmp/l"},
	{rule: "nix-shell --run", rejected: true},
	{rule: "entr -s", rejected: true},
	{rule: "entr -r"},
	{rule: "xterm -e", rejected: true},
	{rule: "parallel", rejected: true},
	{rule: "parallel -X", rejected: true},
	{rule: "parallel --jobs=1 --", rejected: true},
	{rule: "script", rejected: true},
	{rule: "script -q /dev/null", rejected: true},
	{rule: "fish", rejected: true},
	{rule: "dash", rejected: true},
	{rule: "ksh", rejected: true},
	{rule: "csh", rejected: true},
	{rule: "tcsh", rejected: true},
	{rule: "pipenv run", rejected: true},

	{rule: "watch -x"},
	{rule: "watch -x nice"},
	{rule: "watch", rejected: true},
	{rule: "watch -n 2", rejected: true},
	{rule: "watch --exec", rejected: true},
	{rule: "watch -x -n", rejected: true},

	{rule: "direnv exec /foo/bar"},
	{rule: "direnv exec ."},
	{rule: "direnv exec -h"},
	{rule: "direnv exec /foo nice"},
	{rule: "direnv exec /foo watch -x"},
	{rule: "direnv exec /foo watch", rejected: true},
	{rule: "direnv exec watch"},
	{rule: "direnv exec", rejected: true},
	{rule: "nice direnv exec", rejected: true},
	{rule: "nice watch", rejected: true},

	{rule: "docker exec web"},
	{rule: "docker exec web --", rejected: true},
	{rule: "docker exec --user=root web"},
	{rule: "docker --context=default exec web"},
	{rule: "docker exec", rejected: true},
	{rule: "docker exec -u root", rejected: true},
	{rule: "docker exec --user=root", rejected: true},
	{rule: "docker container exec web"},
	{rule: "docker container exec", rejected: true},
	{rule: "docker compose exec web"},
	{rule: "docker compose exec -T", rejected: true},
	{rule: "docker-compose exec web"},
	{rule: "podman exec --latest=true web"},
	{rule: "docker-compose exec", rejected: true},
	{rule: "podman exec web"},
	{rule: "podman exec", rejected: true},
	{rule: "podman container exec web"},
	{rule: "podman container exec", rejected: true},

	{rule: "chroot /srv/root"},
	{rule: "chroot --userspec=u:g /srv/root"},
	{rule: "chroot", rejected: true},
	{rule: "chroot -u root /srv/root", rejected: true},

	{rule: "kubectl exec web --"},
	{rule: "kubectl --context=c exec --container=app web --"},
	{rule: "kubectl exec web", rejected: true},
	{rule: "kubectl exec -c app web --", rejected: true},

	{rule: "docker run --entrypoint= img"},
	{rule: "docker run --rm=true --entrypoint= img"},
	{rule: "docker run img", rejected: true},
	{rule: "docker run --entrypoint=sh img", rejected: true},
	{rule: "docker run --entrypoint= --entrypoint=sh img", rejected: true},
	{rule: "docker run --entrypoint=", rejected: true},
	{rule: "docker container run --entrypoint= img"},
	{rule: "docker container run img", rejected: true},
	{rule: "podman run --entrypoint= img"},
	{rule: "podman run img", rejected: true},
	{rule: "podman container run --entrypoint= img"},
	{rule: "podman container run img", rejected: true},

	{rule: "npx --package=PKG"},
	{rule: "npx --package=a --package=b"},
	{rule: "npx PKG", rejected: true},
	{rule: "npx --package=", rejected: true},
	{rule: "npx --package=p -c", rejected: true},
	{rule: "npm exec --package=p --"},
	{rule: "npm --silent exec --package=p --"},
	{rule: "npm exec --package=p", rejected: true},
	{rule: "npm exec --", rejected: true},
	{rule: "npm x --package=p --"},
	{rule: "npm x", rejected: true},

	{rule: "tmux new-session --"},
	{rule: "tmux new-session -d -sname --"},
	{rule: "tmux new-session work", rejected: true},
	{rule: "tmux new-session -d", rejected: true},
	{rule: "tmux new -d --"},
	{rule: "tmux new", rejected: true},

	{rule: "nsenter --target=1 --"},
	{rule: "nsenter --target=1 --mount --"},
	{rule: "nsenter --target=1 web", rejected: true},
	{rule: "nsenter --mount --", rejected: true},
	{rule: "nsenter -t=1 --", rejected: true},
	{rule: "nsenter", rejected: true},

	{rule: "mise exec --"},
	{rule: "mise exec node@20 --cd=/tmp --"},
	{rule: "mise exec", rejected: true},
	{rule: "mise exec -c --", rejected: true},
	{rule: "mise exec --command=ls --", rejected: true},
	{rule: "mise x --"},
	{rule: "mise x node@20", rejected: true},

	{rule: "nix develop -c"},
	{rule: "nix develop --command"},
	{rule: "nix develop .#ci --command"},
	{rule: "nix develop", rejected: true},
	{rule: "nix develop .#ci", rejected: true},

	{rule: "nice --chdir=/etc/ssh"},
	{rule: "nice -n 19"},
	{rule: "/usr/bin/nice"},
	{rule: "/opt/homebrew/bin/direnv exec", rejected: true},

	{rule: "direnv", rejected: true},
	{rule: "docker", rejected: true},
	{rule: "docker compose", rejected: true},
	{rule: "docker container", rejected: true},
	{rule: "npm", rejected: true},
	{rule: "nix", rejected: true},
	{rule: "direnv exec /foo docker", rejected: true},
	{rule: "watch -x npm", rejected: true},
	{rule: "nice docker"},
	{rule: "sudo -g docker exec web"},
	{rule: "nix-shell"},
	{rule: "flock"},
}

func TestLintWrapperShapes(t *testing.T) {
	t.Parallel()

	for _, test := range shapeTests {
		t.Run(test.rule, func(t *testing.T) {
			t.Parallel()

			tokens := strings.Fields(test.rule)
			why := lintWrapper(tokens, ruleNames(tokens))
			if (why != "") != test.rejected {
				t.Errorf("lintWrapper(%v) = %q, want rejected %v", tokens, why, test.rejected)
			}
			if strings.Contains(why, "does not re-execute") {
				t.Errorf("reason %q claims the program does not re-execute", why)
			}
		})
	}
}

// TestLintWrapperCoversEveryEntry catches a listed program added with no shape case.
func TestLintWrapperCoversEveryEntry(t *testing.T) {
	t.Parallel()

	for _, entry := range wrapperEntries {
		var accepted, rejected bool
		for _, test := range shapeTests {
			tokens := strings.Fields(test.rule)
			if m, ok := entryAt(tokens, 0, ruleNames(tokens)[0]); !ok || m.entry.name() != entry.name() {
				continue
			}
			accepted = accepted || !test.rejected
			rejected = rejected || test.rejected
		}

		if !rejected {
			t.Errorf("%s has no rejected case", entry.name())
		}
		if entry.shape != nil && !accepted {
			t.Errorf("%s has a shape and no accepted case", entry.name())
		}
	}
}

type loadRuleTest struct {
	name string
	file string
	// want lists parts of the load error. The file loads with no warning when it is empty.
	want []string
}

var loadRuleTests = []loadRuleTest{
	{
		name: "a missing directory token names the rule and the shape",
		file: "version: 3\nallow:\n  - wrapper: [direnv, exec]\n",
		want: []string{".cg.yaml", "line 3", "wrapper [direnv, exec]", "[direnv, exec, DIR]", "deny rules reach through it"},
	},
	{name: "an accepted shape in version 3", file: "version: 3\nallow:\n  - wrapper: [direnv, exec, /foo/bar]\n"},
	{
		name: "version 1 names version 3",
		file: "version: 1\nallow:\n  - wrapper: [direnv, exec, /foo/bar]\n",
		want: []string{"wrapper [direnv, exec, /foo/bar]", "version: 3"},
	},
	{
		name: "version 2 names version 3",
		file: "version: 2\nallow:\n  - wrapper: [direnv, exec, /foo/bar]\n",
		want: []string{"version: 3"},
	},
	{
		name: "a guarded program in the middle of a rule needs version 3",
		file: "version: 2\nallow:\n  - wrapper: [nice, docker, --context, x, exec, web]\n",
		want: []string{"version: 3"},
	},
	{
		name: "a guarded program as a flag's value needs version 3",
		file: "version: 1\nallow:\n  - wrapper: [sudo, -g, docker]\n",
		want: []string{"version: 3"},
	},
	{name: "the same rule in version 3", file: "version: 3\nallow:\n  - wrapper: [sudo, -g, docker]\n"},
	{
		name: "version 3 keeps strict keys",
		file: "version: 3\nallow:\n  - prefix: [ls]\n    sanbox: go\n",
		want: []string{"sanbox"},
	},
	{
		name: "a path is judged by its name",
		file: "version: 3\nallow:\n  - wrapper: [./scripts/watch]\n",
		want: []string{"judged by the name of its file", "[watch, -x]"},
	},
	{
		name: "every rejected rule is reported",
		file: "version: 3\nallow:\n  - wrapper: [ssh]\n  - wrapper: [pipenv, run]\n",
		want: []string{"ssh runs its command through a shell on another host", "Pipfile script"},
	},
	{
		name: "a strict prefix of an entry names the shape",
		file: "version: 3\nallow:\n  - wrapper: [direnv]\n",
		want: []string{"wrapper [direnv]", "partway through", "[direnv, exec, DIR]"},
	},
	{
		name: "a strict prefix after a complete shape",
		file: "version: 3\nallow:\n  - wrapper: [direnv, exec, /foo, docker]\n",
		want: []string{"partway through", "docker exec"},
	},
	{name: "a program in the middle of a rule needs no whole entry", file: "version: 3\nallow:\n  - wrapper: [nice, docker]\n"},
}

func TestLoadLintsWrapperRules(t *testing.T) {
	t.Parallel()

	for _, test := range loadRuleTests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			s, err := Load(LoadOptions{
				GlobalPath:  filepath.Join(t.TempDir(), "absent.yaml"),
				ProjectRoot: writeProject(t, test.file),
			})
			if len(test.want) == 0 {
				if err != nil {
					t.Fatalf("Load() error: %v", err)
				}
				if got := s.Warnings(); len(got) != 0 {
					t.Errorf("warnings = %v, want none", WarningMessages(got))
				}

				return
			}

			if err == nil {
				t.Fatal("Load() succeeded, want an error")
			}
			for _, part := range test.want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("error %q lacks %q", err, part)
				}
			}
		})
	}
}

// ruleFrom builds a rule from space separated tokens. A leading "wrapper", "v2wrapper",
// "sandboxed", "boxed", "exact", or "boxedexact" says what kind it is, and any other rule is a prefix
// allow. The two boxed kinds name another sandbox than "sandboxed" does. A "project" or "global"
// before all of that sets the file the rule came from, and a rule without one has no layer.
func ruleFrom(spec string) Rule {
	fields := strings.Fields(spec)
	switch fields[0] {
	case "project", "global":
		r := ruleFrom(strings.Join(fields[1:], " "))
		r.layer = layerProject
		if fields[0] == "global" {
			r.layer = layerGlobal
		}

		return r
	case "foo":
		return permitting(ruleFrom(strings.Join(fields[1:], " ")), "FOO")
	case "preload":
		return permitting(ruleFrom(strings.Join(fields[1:], " ")), "LD_PRELOAD")
	case "wrapper":
		return wrapperRule(fields[1:]...)
	case "v2wrapper":
		r := wrapperRule(fields[1:]...)
		r.version = 2

		return r
	case "sandboxed":
		r := prefixRule(fields[1:]...)
		r.Sandbox = "go"

		return r
	case "boxed":
		r := prefixRule(fields[1:]...)
		r.Sandbox = "lint"

		return r
	case "exact":
		return Rule{Exact: fields[1:], kind: KindExact}
	case "sandboxedexact":
		return Rule{Exact: fields[1:], kind: KindExact, Sandbox: "go"}
	case "boxedexact":
		return Rule{Exact: fields[1:], kind: KindExact, Sandbox: "lint"}
	}

	return prefixRule(fields...)
}

type chainTest struct {
	name  string
	rules []string
	argv  string
	env   []string
	// links maps a program token to the path it resolves to, as a symlink would.
	links map[string]string
	mode  Mode

	want        Decision
	wantSandbox string
	wantBadEnvs []string
	// wantLost is set when the refusal keeps a command in its sandbox.
	wantLost bool
	// wantChain is the number of chain layers, or zero when not checked.
	wantChain int
	// wantSkips are the reasons rules did not peel, so a rule that merely failed to match fails.
	wantSkips []SkipReason
}

var chainTests = []chainTest{
	{
		name:  "direnv exec peels to the inner rule",
		rules: []string{"wrapper direnv exec /foo/bar", "make test"},
		argv:  "direnv exec /foo/bar make test",
		want:  DecisionRun, wantChain: 2,
	},
	{
		name:  "another directory does not match",
		rules: []string{"wrapper direnv exec /foo/bar", "make test"},
		argv:  "direnv exec /other make test",
		want:  DecisionPrompt,
	},
	{
		name:  "tokens after a shape peel as one rule",
		rules: []string{"wrapper direnv exec /foo nice", "make"},
		argv:  "direnv exec /foo nice make",
		want:  DecisionRun, wantChain: 2,
	},
	{
		name:      "a link to a listed program does not peel under a partial rule",
		rules:     []string{"wrapper mydirenv exec", "make"},
		argv:      "mydirenv exec /foo/bar make test",
		links:     map[string]string{"mydirenv": "/usr/bin/direnv"},
		want:      DecisionPrompt,
		wantSkips: []SkipReason{SkipContract},
	},
	{
		name:      "a link in the tail does not peel",
		rules:     []string{"wrapper direnv exec /foo ./mywatch", "make"},
		argv:      "direnv exec /foo ./mywatch make",
		links:     map[string]string{"./mywatch": "/usr/bin/watch"},
		want:      DecisionPrompt,
		wantSkips: []SkipReason{SkipContract},
	},
	{
		name:  "a shorter passing rule peels past a longer failing one",
		rules: []string{"wrapper nice", "wrapper nice mywatch", "mywatch make"},
		argv:  "nice mywatch make",
		links: map[string]string{"mywatch": "/usr/bin/watch"},
		want:  DecisionRun, wantChain: 2,
		wantSkips: []SkipReason{SkipContract},
	},

	{
		name:  "direnv refuses its own diff",
		rules: []string{"wrapper direnv exec .", "make"},
		argv:  "direnv exec . make",
		env:   []string{"DIRENV_DIFF", "FOO"},
		want:  DecisionRefuse, wantBadEnvs: []string{"DIRENV_DIFF", "FOO"},
	},
	{
		name:  "the npm script shell is refused under npx",
		rules: []string{"wrapper npx --package=p", "make"},
		argv:  "npx --package=p make",
		env:   []string{"npm_config_script_shell"},
		want:  DecisionRefuse, wantBadEnvs: []string{"npm_config_script_shell"},
	},
	{
		name:  "the docker host is refused under docker exec",
		rules: []string{"wrapper docker exec web", "make"},
		argv:  "docker exec web make",
		env:   []string{"DOCKER_HOST"},
		want:  DecisionRefuse, wantBadEnvs: []string{"DOCKER_HOST"},
	},
	{
		name:  "a listed program behind another wrapper makes the whole chain strict",
		rules: []string{"wrapper nice", "wrapper direnv exec .", "make"},
		argv:  "nice direnv exec . make",
		env:   []string{"FOO"},
		want:  DecisionRefuse, wantBadEnvs: []string{"FOO"},
	},
	{
		name:  "a listed program in the middle of a rule makes it strict",
		rules: []string{"wrapper npm --silent exec --package=p --", "make"},
		argv:  "npm --silent exec --package=p -- make",
		env:   []string{"FOO"},
		want:  DecisionRefuse, wantBadEnvs: []string{"FOO"},
	},
	{
		name:  "a command headed by a listed program is strict under a plain rule",
		rules: []string{"direnv exec /foo"},
		argv:  "direnv exec /foo make",
		env:   []string{"FOO"},
		want:  DecisionRefuse, wantBadEnvs: []string{"FOO"},
	},
	{
		name:  "the same inner rule is unaffected without the listed program",
		rules: []string{"wrapper nice", "make"},
		argv:  "nice make",
		env:   []string{"FOO"},
		want:  DecisionRun,
	},
	{
		name:  "a new dangerous name is refused on any command",
		rules: []string{"make"},
		argv:  "make",
		env:   []string{"BASH_ENV", "DIRENV_BASH", "DIRENV_CONFIG", "DIRENV_DIFF", "HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"},
		want:  DecisionRefuse,
		wantBadEnvs: []string{
			"BASH_ENV", "DIRENV_BASH", "DIRENV_CONFIG", "DIRENV_DIFF", "HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
		},
	},

	{
		name:  "a sandbox under direnv exec applies",
		rules: []string{"wrapper direnv exec /foo/bar", "sandboxed make"},
		argv:  "direnv exec /foo/bar make",
		want:  DecisionRun, wantSandbox: "go",
	},
	{
		name:  "a sandbox under docker exec refuses",
		rules: []string{"wrapper docker exec web", "sandboxed make"},
		argv:  "docker exec web make",
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "a sandbox under kubectl exec refuses",
		rules: []string{"wrapper kubectl exec web --", "sandboxed make"},
		argv:  "kubectl exec web -- make",
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "a sandbox under tmux refuses",
		rules: []string{"wrapper tmux new -d --", "sandboxed make"},
		argv:  "tmux new -d -- make test",
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "the sandbox refusal holds under allow-all",
		rules: []string{"wrapper docker exec web", "sandboxed make"},
		argv:  "docker exec web make",
		mode:  ModeAllowAll,
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "the listed program may sit at any layer",
		rules: []string{"wrapper nice", "wrapper docker exec web", "sandboxed make"},
		argv:  "nice docker exec web make",
		mode:  ModeAllowAll,
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "a listed program behind direnv takes both guards",
		rules: []string{"wrapper direnv exec /foo docker exec web", "sandboxed make"},
		argv:  "direnv exec /foo docker exec web make",
		mode:  ModeAllowAll,
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "a link to docker is remote",
		rules: []string{"wrapper mydocker exec web", "sandboxed make"},
		argv:  "mydocker exec web make",
		links: map[string]string{"mydocker": "/usr/bin/docker"},
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "a rule that fails at match time still keeps the sandbox",
		rules: []string{"wrapper mypodman exec", "mypodman", "sandboxed make"},
		argv:  "mypodman exec make",
		links: map[string]string{"mypodman": "/usr/bin/podman"},
		mode:  ModeAllowAll,
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "the final command keeps its sandbox behind a wrapper",
		rules: []string{"wrapper nice", "sandboxed docker ps"},
		argv:  "nice docker ps",
		want:  DecisionRun, wantSandbox: "go",
	},
	{
		name:  "an allow that outranks the chain still decides",
		rules: []string{"wrapper docker exec web", "docker exec web make", "sandboxed make"},
		argv:  "docker exec web make",
		want:  DecisionRun,
	},

	{
		name:  "tmux would read a trailing semicolon as its own separator",
		rules: []string{"wrapper tmux new -d --", "make"},
		argv:  "tmux new -d -- make ; run-shell",
		want:  DecisionPrompt,
	},
	{
		name:  "tmux keeps an escaped semicolon as text",
		rules: []string{"wrapper tmux new -d --", "make"},
		argv:  `tmux new -d -- make \; x`,
		want:  DecisionRun,
	},
	{
		name:  "a trailing semicolon on the last argument ends nothing",
		rules: []string{"wrapper tmux new -d --", "make"},
		argv:  "tmux new -d -- make x;",
		want:  DecisionRun,
	},
}

func TestEvaluateLintedChains(t *testing.T) {
	t.Parallel()

	for _, test := range chainTests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var allow []Rule
			for _, spec := range test.rules {
				allow = append(allow, ruleFrom(spec))
			}

			rs := buildWrapperRuleset(wrapperTest{allow: allow}, false)
			if test.mode != "" {
				rs.Mode = test.mode
			}

			env := map[string]string{}
			for _, name := range test.env {
				env[name] = "x"
			}

			argv := strings.Fields(test.argv)
			subj := identitySubject(argv)
			if path, ok := test.links[argv[0]]; ok {
				subj.Resolved = append([]string{path}, argv[1:]...)
			}

			var calls []string
			got := rs.Evaluate(subj, env, stubResolver(test.links, &calls))

			if got.Decision != test.want {
				t.Fatalf("decision = %v, want %v (skips %v)", got.Decision, test.want, got.Skipped)
			}
			if got.Sandbox() != test.wantSandbox {
				t.Errorf("sandbox = %q, want %q", got.Sandbox(), test.wantSandbox)
			}
			if !slices.Equal(got.BadEnvs, test.wantBadEnvs) {
				t.Errorf("bad envs = %v, want %v", got.BadEnvs, test.wantBadEnvs)
			}
			if (got.SandboxLoss != nil) != test.wantLost {
				t.Errorf("sandbox loss = %+v, want lost %v", got.SandboxLoss, test.wantLost)
			}
			if test.wantLost && RuleSection(got) != "allow" {
				t.Errorf("section = %q, want allow", RuleSection(got))
			}
			if test.wantSkips != nil && !slices.Equal(skipReasons(got), test.wantSkips) {
				t.Errorf("skips = %v, want reasons %v", got.Skipped, test.wantSkips)
			}
			if test.wantChain > 0 && len(got.Chain) != test.wantChain {
				t.Errorf("chain length = %d, want %d", len(got.Chain), test.wantChain)
			}
		})
	}
}

type addGuardedTest struct {
	name   string
	layer  string
	tokens string
	// file is the layer's file before the add. It is absent when empty.
	file string

	wantErr string
}

var addGuardedTests = []addGuardedTest{
	{name: "a new project file declares version 3", layer: ProjectLayerLabel, tokens: "direnv exec /foo"},
	{name: "a new global file declares version 3", layer: GlobalLayerLabel, tokens: "direnv exec /foo"},
	{name: "a new file for a mid-rule program", layer: ProjectLayerLabel, tokens: "nice docker --context x exec web"},
	{
		name: "a version 1 file is refused", layer: ProjectLayerLabel, tokens: "direnv exec /foo",
		file: "version: 1\n", wantErr: "version: 3",
	},
	{
		name: "a version 2 file is refused for a mid-rule program", layer: ProjectLayerLabel,
		tokens: "nice docker --context x exec web", file: "version: 2\n", wantErr: "version: 3",
	},
	{
		name: "a rejected shape is refused", layer: ProjectLayerLabel, tokens: "direnv exec",
		wantErr: "[direnv, exec, DIR]",
	},
	{
		name: "a strict prefix of an entry is refused", layer: ProjectLayerLabel, tokens: "direnv",
		wantErr: "[direnv, exec, DIR]",
	},
}

func TestAddGuardedWrapperRule(t *testing.T) {
	t.Parallel()

	for _, test := range addGuardedTests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			global := filepath.Join(t.TempDir(), "approve.yaml")
			path := global
			if test.layer == ProjectLayerLabel {
				path = filepath.Join(root, ".cg.yaml")
			}
			if test.file != "" {
				if err := os.WriteFile(path, []byte(test.file), 0o600); err != nil {
					t.Fatalf("writing rules: %v", err)
				}
			}

			s, err := Load(LoadOptions{GlobalPath: global, ProjectRoot: root})
			if err != nil {
				t.Fatalf("Load() error: %v", err)
			}

			rule := NewRule(KindWrapper, strings.Fields(test.tokens), "")
			_, err = s.Add(test.layer, SectionAllow, rule, AddOptions{Strategy: WriteFresh})

			if test.wantErr != "" {
				if !errors.Is(err, ErrInvalidRule) || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("Add() error = %v, want an invalid rule naming %q", err, test.wantErr)
				}
				got, readErr := os.ReadFile(path)
				if test.file == "" && !os.IsNotExist(readErr) {
					t.Errorf("a refused add created %s", path)
				}
				if test.file != "" && string(got) != test.file {
					t.Errorf("a refused add changed the file to %q", got)
				}

				return
			}

			if err != nil {
				t.Fatalf("Add() error: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading rules: %v", err)
			}
			if !strings.HasPrefix(string(got), "version: 3\n") {
				t.Errorf("new file = %q, want version 3", got)
			}
		})
	}
}

type lostSuiteTest struct {
	name  string
	entry string
	want  string
}

var lostSuiteTests = []lostSuiteTest{
	{name: "a command refused only for its sandbox", entry: "command: [lost]", want: TestFail},
	{name: "a command a rule refuses", entry: "command: [denied]", want: TestPass},
	{name: "a shell string refused only for a sandbox", entry: "shell: lost && ok", want: TestFail},
	{name: "a shell string that a rule refuses too", entry: "shell: lost && denied", want: TestPass},
}

// TestSuiteRefuseNeverPassesOnALostSandbox catches a tests: entry that reads a refusal made only to
// keep a command sandboxed as the refusal it expects.
func TestSuiteRefuseNeverPassesOnALostSandbox(t *testing.T) {
	t.Parallel()

	judge := func(_ *Ruleset, _ string, call TestCall) TestJudgement {
		switch call.Argv[0] {
		case "lost":
			return TestJudgement{Decision: DecisionRefuse, Lost: "the sandbox would be lost"}
		case "denied":
			return TestJudgement{Decision: DecisionRefuse}
		}

		return TestJudgement{Decision: DecisionRun}
	}

	for _, test := range lostSuiteTests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			raw := []byte("version: 3\ntests:\n  - " + test.entry + "\n    expect: refuse\n")
			suite, ok := newTestSuite(raw, layerProject, "", t.TempDir(), newTildeEnv(nil, nil))
			if !ok {
				t.Fatal("no tests parsed")
			}

			got := suite.Run(judge)
			if len(got.Results) != 1 || got.Results[0].Status != test.want {
				t.Errorf("results = %+v, issues = %v, want %s", got.Results, got.Issues, test.want)
			}
		})
	}
}
