package complete_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gechr/clib/complete"
	"github.com/stretchr/testify/require"
)

// These tests execute the generated completion scripts through the real shells
// and assert how the dynamic-completion handler is invoked. They complement the
// golden tests (which lock the generated text) by locking the runtime behavior:
// context forwarding, the "--" terminator, positional slot selection, and the
// cross-scope short-alias guard. Each shell is skipped when it is not installed.

// genForwardShortCollision builds two sibling subcommands that both use -p for
// different long flags, exercising the cross-scope short-alias guard in
// allForwardableSpecs.
func genForwardShortCollision() *complete.Generator {
	return &complete.Generator{
		AppName: "myapp",
		Subs: []complete.SubSpec{
			{
				Name:  "one",
				Terse: "First group",
				Specs: []complete.Spec{
					{
						LongFlag:  "profile",
						ShortFlag: "p",
						Terse:     "Profile",
						HasArg:    true,
						Forward:   true,
					},
					{LongFlag: "target", Terse: "Target", HasArg: true, Dynamic: "target"},
				},
			},
			{
				Name:  "two",
				Terse: "Second group",
				Specs: []complete.Spec{
					{
						LongFlag:  "project",
						ShortFlag: "p",
						Terse:     "Project",
						HasArg:    true,
						Forward:   true,
					},
					{LongFlag: "target", Terse: "Target", HasArg: true, Dynamic: "target"},
				},
			},
		},
	}
}

// shellQuote single-quotes s for safe interpolation into a shell command.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func lookShell(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s not installed; skipping shell execution test", name)
	}
	return path
}

// completionEnv writes a stub binary that records the handler invocation to a
// log file plus the generated completion script, and returns the temp dir and
// log path. The stub is named after the generator's app so the script's
// "<app> --@complete=..." calls resolve to it via PATH.
// completionEnv returns (dir, scriptPath, logPath).
func completionEnv(t *testing.T, gen *complete.Generator, shell string) (string, string, string) {
	t.Helper()
	stub := "#!/usr/bin/env bash\nprintf '%s\\n' \"$*\" >> \"$CLIB_COMPLETE_LOG\"\necho candidate\n"
	return completionEnvWithStub(t, gen, shell, stub)
}

func completionEnvWithStub(
	t *testing.T,
	gen *complete.Generator,
	shell string,
	stub string,
) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "handler.log")

	require.NoError(t, os.WriteFile(filepath.Join(dir, gen.AppName), []byte(stub), 0o755))

	var buf strings.Builder
	require.NoError(t, gen.Print(&buf, shell))
	scriptPath := filepath.Join(dir, "completion."+shell)
	require.NoError(t, os.WriteFile(scriptPath, []byte(buf.String()), 0o644))
	return dir, scriptPath, logPath
}

func shellEnv(dir, logPath string) []string {
	return append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"CLIB_COMPLETE_LOG="+logPath,
	)
}

func readHandlerLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(t, err)
	return strings.TrimSpace(string(data))
}

// driveBash sources the bash completion, simulates the given COMP_WORDS with the
// cursor at cword, invokes the completion function, and returns the recorded
// handler invocation.
func driveBash(t *testing.T, gen *complete.Generator, words []string, cword int) string {
	t.Helper()
	bash := lookShell(t, "bash")
	dir, scriptPath, logPath := completionEnv(t, gen, "bash")

	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shellQuote(w)
	}
	cur, prev := "", ""
	if cword < len(words) {
		cur = words[cword]
	}
	if cword > 0 && cword-1 < len(words) {
		prev = words[cword-1]
	}
	compFunc := "_" + strings.ReplaceAll(gen.AppName, "-", "_")

	driver := strings.Join([]string{
		"source " + shellQuote(scriptPath),
		"COMP_WORDS=(" + strings.Join(quoted, " ") + ")",
		"COMP_CWORD=" + strconv.Itoa(cword),
		compFunc + " " + gen.AppName + " " + shellQuote(cur) + " " + shellQuote(prev),
	}, "\n")

	cmd := exec.Command(bash, "--norc", "-c", driver)
	cmd.Env = shellEnv(dir, logPath)
	_ = cmd.Run() // completion may exit non-zero; the recorded log is what matters
	return readHandlerLog(t, logPath)
}

func driveBashReplies(
	t *testing.T,
	gen *complete.Generator,
	stub string,
	words []string,
) []string {
	t.Helper()
	cword := len(words) - 1
	bash := lookShell(t, "bash")
	dir, scriptPath, logPath := completionEnvWithStub(t, gen, "bash", stub)

	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shellQuote(w)
	}
	cur, prev := "", ""
	if cword < len(words) {
		cur = words[cword]
	}
	if cword > 0 && cword-1 < len(words) {
		prev = words[cword-1]
	}
	compFunc := "_" + strings.ReplaceAll(gen.AppName, "-", "_")

	driver := strings.Join([]string{
		"source " + shellQuote(scriptPath),
		"COMP_WORDS=(" + strings.Join(quoted, " ") + ")",
		"COMP_CWORD=" + strconv.Itoa(cword),
		compFunc + " " + gen.AppName + " " + shellQuote(cur) + " " + shellQuote(prev),
		`printf '%s\0' "${COMPREPLY[@]}"`,
	}, "\n")

	cmd := exec.Command(bash, "--norc", "-c", driver)
	cmd.Env = shellEnv(dir, logPath)
	out, _ := cmd.Output()
	got := strings.TrimSuffix(string(out), "\x00")
	if got == "" {
		return nil
	}
	return strings.Split(got, "\x00")
}

// driveFish sources the fish completion and asks fish to complete the given
// command line (a trailing space requests completion of the next token).
func driveFish(t *testing.T, gen *complete.Generator, line string) string {
	t.Helper()
	fish := lookShell(t, "fish")
	dir, scriptPath, logPath := completionEnv(t, gen, "fish")

	driver := "source " + shellQuote(
		scriptPath,
	) + "\ncomplete -C " + shellQuote(
		line,
	) + " >/dev/null\n"
	cmd := exec.Command(fish, "--no-config", "-c", driver)
	cmd.Env = shellEnv(dir, logPath)
	_ = cmd.Run()
	return readHandlerLog(t, logPath)
}

// driveNu drives the Nushell completion via `nu --ide-complete`: it writes the
// generated externs followed by the command line being completed, then asks
// Nushell for the candidates at the end-of-file cursor. The trailing space in
// line requests completion of the next token. Unlike the other shells, Nushell
// selects the matching `extern` by the leading run of bare words, so global
// flags must follow the subcommand (the idiomatic Nushell ordering).
func driveNu(t *testing.T, gen *complete.Generator, line string) string {
	t.Helper()
	nu := lookShell(t, "nu")
	dir, scriptPath, logPath := completionEnv(t, gen, "nu")

	script, err := os.ReadFile(scriptPath)
	require.NoError(t, err)
	probe := string(script) + "\n" + line
	probePath := filepath.Join(dir, "probe.nu")
	require.NoError(t, os.WriteFile(probePath, []byte(probe), 0o644))

	cmd := exec.Command(nu, "--ide-complete", strconv.Itoa(len(probe)), probePath)
	cmd.Env = shellEnv(dir, logPath)
	_ = cmd.Run()
	return readHandlerLog(t, logPath)
}

// driveNuCandidates drives the Nushell completion like driveNu, but returns the
// candidate list rather than the handler log. It runs Nushell inside the temp
// directory so that any fallback to Nushell's built-in file completion shows up
// as the directory's own file names.
func driveNuCandidates(t *testing.T, gen *complete.Generator, line string) []string {
	t.Helper()
	nu := lookShell(t, "nu")
	dir, scriptPath, logPath := completionEnv(t, gen, "nu")

	script, err := os.ReadFile(scriptPath)
	require.NoError(t, err)
	probe := string(script) + "\n" + line
	probePath := filepath.Join(dir, "probe.nu")
	require.NoError(t, os.WriteFile(probePath, []byte(probe), 0o644))

	cmd := exec.Command(nu, "--ide-complete", strconv.Itoa(len(probe)), probePath)
	cmd.Env = shellEnv(dir, logPath)
	cmd.Dir = dir
	out, err := cmd.Output()
	require.NoError(t, err)

	var result struct {
		Completions []string `json:"completions"`
	}
	require.NoError(t, json.Unmarshal(out, &result))
	return result.Completions
}

// TestNuFileFallback locks the fix for Nushell offering the working directory's
// files alongside subcommands: an `extern` without a rest positional falls back
// to Nushell's built-in file completion, so commands that take no positionals
// bind rest to a completer returning nothing. Commands that do take path args
// must still complete files.
func TestNuFileFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want []string
	}{
		{
			name: "root offers only subcommands",
			line: "myapp ",
			want: []string{"myapp edit", "myapp list"},
		},
		{
			name: "argless subcommand offers nothing",
			line: "myapp list ",
			want: []string{},
		},
		{
			name: "path args still complete files",
			line: "myapp edit ",
			want: []string{"completion.nu", "myapp", "probe.nu"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, driveNuCandidates(t, genPathArgs(), tt.line))
		})
	}
}

// driveZshForwarded sources the zsh completion and runs its forwarded-flags
// helper over the given words, returning the collected __fwd entries. Driving
// zsh's full _arguments flow headlessly is unreliable, so this exercises the
// clib-authored collection logic (forwarding, the "--" terminator, and the
// short-alias guard) directly.
func driveZshForwarded(t *testing.T, gen *complete.Generator, words []string, current int) string {
	t.Helper()
	zsh := lookShell(t, "zsh")
	dir, scriptPath, logPath := completionEnv(t, gen, "zsh")

	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shellQuote(w)
	}
	helper := "_" + strings.ReplaceAll(gen.AppName, "-", "_") + "_forwarded_flags"

	driver := strings.Join([]string{
		"source " + shellQuote(scriptPath) + " 2>/dev/null",
		"words=(" + strings.Join(quoted, " ") + ")",
		"CURRENT=" + strconv.Itoa(current),
		helper,
		`print -r -- "${__fwd[*]}"`,
	}, "\n")

	cmd := exec.Command(zsh, "-f", "-c", driver)
	cmd.Env = shellEnv(dir, logPath)
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

// execCase is a single command-line scenario expressed for every shell driver.
type execCase struct {
	name string
	gen  *complete.Generator

	words []string // bash COMP_WORDS / zsh words (incl. app name and trailing "")
	cword int      // bash cursor index
	zsh   int      // zsh CURRENT (1-based, points at the cursor token)
	line  string   // fish command line (trailing space = complete next token)

	wantHandler string // exact handler invocation ("$*" the handler is called with)
	wantFwd     string // expected zsh "${__fwd[*]}" (zsh helper level)
}

func execCases() []execCase {
	fv := genForwardFlagValue()
	da := genForwardDynamicArgs()
	col := genForwardShortCollision()

	return []execCase{
		{
			name:        "flag_value_forwards_context",
			gen:         fv,
			words:       []string{"myapp", "-p", "prod", "deploy", "--target", ""},
			cword:       5,
			zsh:         6,
			line:        "myapp -p prod deploy --target ",
			wantHandler: "--@complete=target -- --profile=prod",
			wantFwd:     "--profile=prod",
		},
		{
			name:        "positional_slot0_no_context",
			gen:         da,
			words:       []string{"myapp", ""},
			cword:       1,
			zsh:         2,
			line:        "myapp ",
			wantHandler: "--@complete=items --",
			wantFwd:     "",
		},
		{
			name:        "positional_slot0_forwarded_equals",
			gen:         da,
			words:       []string{"myapp", "--category=alpha", ""},
			cword:       2,
			zsh:         3,
			line:        "myapp --category=alpha ",
			wantHandler: "--@complete=items -- --category=alpha",
			wantFwd:     "--category=alpha",
		},
		{
			name:        "positional_real_arg_advances_slot",
			gen:         da,
			words:       []string{"myapp", "--category=alpha", "widget", ""},
			cword:       3,
			zsh:         4,
			line:        "myapp --category=alpha widget ",
			wantHandler: "--@complete=values -- --category=alpha widget",
			wantFwd:     "--category=alpha",
		},
		{
			name:        "terminator_stops_forwarding",
			gen:         da,
			words:       []string{"myapp", "--", "--category", "alpha", ""},
			cword:       4,
			zsh:         5,
			line:        "myapp -- --category alpha ",
			wantHandler: "--@complete=values -- --category alpha",
			wantFwd:     "",
		},
		{
			name:        "collision_short_not_forwarded",
			gen:         col,
			words:       []string{"myapp", "two", "-p", "acme", "--target", ""},
			cword:       5,
			zsh:         6,
			line:        "myapp two -p acme --target ",
			wantHandler: "--@complete=target --",
			wantFwd:     "",
		},
		{
			name:        "collision_long_forwarded",
			gen:         col,
			words:       []string{"myapp", "two", "--project", "acme", "--target", ""},
			cword:       5,
			zsh:         6,
			line:        "myapp two --project acme --target ",
			wantHandler: "--@complete=target -- --project=acme",
			wantFwd:     "--project=acme",
		},
	}
}

func TestShellExec_Bash(t *testing.T) {
	for _, tc := range execCases() {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.wantHandler, driveBash(t, tc.gen, tc.words, tc.cword))
		})
	}
}

func TestShellExec_Fish(t *testing.T) {
	for _, tc := range execCases() {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.wantHandler, driveFish(t, tc.gen, tc.line))
		})
	}
}

func TestShellExec_ZshForwardedFlags(t *testing.T) {
	for _, tc := range execCases() {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.wantFwd, driveZshForwarded(t, tc.gen, tc.words, tc.zsh),
				"zsh forwarded-flags helper produced unexpected context")
		})
	}
}

func TestShellExec_BashDynamicValuesPreserveSpaces(t *testing.T) {
	gen := &complete.Generator{
		AppName: "myapp",
		Specs: []complete.Spec{
			{LongFlag: "status", Terse: "Status", HasArg: true, Dynamic: "status"},
		},
	}
	stub := "#!/usr/bin/env bash\nprintf '%s\\n' 'To Do' 'In Progress' Done\n"

	require.Equal(t,
		[]string{"In Progress"},
		driveBashReplies(t, gen, stub, []string{"myapp", "--status", "In"}),
	)
	require.Equal(t,
		[]string{"To Do", "In Progress", "Done"},
		driveBashReplies(t, gen, stub, []string{"myapp", "--status", ""}),
	)
}

func TestShellExec_BashCommaDynamicValuesPreserveSpaces(t *testing.T) {
	gen := &complete.Generator{
		AppName: "myapp",
		Specs: []complete.Spec{
			{
				LongFlag:  "status",
				Terse:     "Status",
				HasArg:    true,
				Dynamic:   "status",
				CommaList: true,
			},
		},
	}
	stub := "#!/usr/bin/env bash\nprintf '%s\\n' 'To Do' 'In Progress' Done\n"

	require.Equal(t,
		[]string{"To Do,In Progress"},
		driveBashReplies(t, gen, stub, []string{"myapp", "--status", "To Do,In"}),
	)
}

func TestShellExec_BashCSVShortFlagCompletesAfterComma(t *testing.T) {
	gen := &complete.Generator{
		AppName: "myapp",
		Specs: []complete.Spec{{
			ShortFlag: "r", HasArg: true, Dynamic: "route", CommaList: true,
		}},
	}
	stub := "#!/usr/bin/env bash\nprintf '%s\\n' a b\n"

	require.Equal(t,
		[]string{"a,b"},
		driveBashReplies(t, gen, stub, []string{"myapp", "-r", "a,"}),
	)
}

func TestShellExec_Nu(t *testing.T) {
	fv := genForwardFlagValue()
	da := genForwardDynamicArgs()
	col := genForwardShortCollision()

	// Nushell command lines place global flags after the subcommand, matching how
	// Nushell resolves the `extern` by the leading bare words. The expected
	// handler invocations are identical to the other shells.
	cases := []struct {
		name string
		gen  *complete.Generator
		line string
		want string
	}{
		{
			name: "flag_value_forwards_context",
			gen:  fv,
			line: "myapp deploy -p prod --target ",
			want: "--@complete=target -- --profile=prod",
		},
		{
			name: "positional_slot0_no_context",
			gen:  da,
			line: "myapp ",
			want: "--@complete=items --",
		},
		{
			name: "positional_slot0_forwarded_equals",
			gen:  da,
			line: "myapp --category=alpha ",
			want: "--@complete=items -- --category=alpha",
		},
		{
			name: "positional_real_arg_advances_slot",
			gen:  da,
			line: "myapp --category=alpha widget ",
			want: "--@complete=values -- --category=alpha widget",
		},
		{
			name: "terminator_stops_forwarding",
			gen:  da,
			line: "myapp -- --category alpha ",
			want: "--@complete=values -- --category alpha",
		},
		{
			name: "collision_short_not_forwarded",
			gen:  col,
			line: "myapp two -p acme --target ",
			want: "--@complete=target --",
		},
		{
			name: "collision_long_forwarded",
			gen:  col,
			line: "myapp two --project acme --target ",
			want: "--@complete=target -- --project=acme",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, driveNu(t, tc.gen, tc.line))
		})
	}
}

// driveFishCandidates sources the fish completion and returns the candidate
// values fish offers for line, without their descriptions.
func driveFishCandidates(t *testing.T, gen *complete.Generator, line string) []string {
	t.Helper()
	fish := lookShell(t, "fish")
	dir, scriptPath, logPath := completionEnv(t, gen, "fish")

	driver := "source " + shellQuote(scriptPath) + "\ncomplete -C " + shellQuote(line) + "\n"
	cmd := exec.Command(fish, "--no-config", "-c", driver)
	cmd.Env = shellEnv(dir, logPath)
	out, err := cmd.Output()
	require.NoError(t, err)

	var got []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		value, _, _ := strings.Cut(line, "\t")
		got = append(got, value)
	}
	return got
}

// TestShellExec_SoleArgs locks that sole arguments are offered only for the
// first word, alongside the root's other first-word candidates, and only once
// that word is a non-empty prefix of one.
func TestShellExec_SoleArgs(t *testing.T) {
	flagOnly := genSoleArgs()
	dynamic := genSoleArgsDynamic()
	stub := "#!/usr/bin/env bash\necho candidate\n"

	t.Run("bash", func(t *testing.T) {
		require.Equal(t,
			[]string{"+update"},
			driveBashReplies(t, flagOnly, stub, []string{"myapp", "+u"}),
		)
		require.Equal(t,
			[]string{"--verbose", "-v"},
			driveBashReplies(t, flagOnly, stub, []string{"myapp", ""}),
		)
		require.Empty(t, driveBashReplies(t, flagOnly, stub, []string{"myapp", "-v", "+u"}))
		require.Equal(t,
			[]string{"--verbose", "-v", "candidate"},
			driveBashReplies(t, dynamic, stub, []string{"myapp", ""}),
		)
		require.Equal(t,
			[]string{"+update", "+version"},
			driveBashReplies(t, dynamic, stub, []string{"myapp", "+"}),
		)
		require.Equal(t,
			[]string{"candidate"},
			driveBashReplies(t, dynamic, stub, []string{"myapp", "widget", ""}),
		)
	})

	t.Run("fish", func(t *testing.T) {
		require.Equal(t, []string{"+update"}, driveFishCandidates(t, flagOnly, "myapp +"))
		require.Empty(t, driveFishCandidates(t, flagOnly, "myapp "))
		// Fish's fuzzy matching must not offer a sole argument for a word
		// that only appears inside it.
		require.Empty(t, driveFishCandidates(t, flagOnly, "myapp up"))
		require.Empty(t, driveFishCandidates(t, flagOnly, "myapp +U"))
		// A quoted or escaped word compares by its value.
		require.Equal(t, []string{"+update"}, driveFishCandidates(t, flagOnly, `myapp "+`))
		require.Equal(t, []string{"+update"}, driveFishCandidates(t, flagOnly, `myapp \+`))
		require.Empty(t, driveFishCandidates(t, flagOnly, "myapp -v +"))
		require.Equal(t,
			[]string{"candidate"},
			driveFishCandidates(t, dynamic, "myapp "),
		)
		require.Equal(t,
			[]string{"+update", "+version"},
			driveFishCandidates(t, dynamic, "myapp +"),
		)
		require.Equal(t,
			[]string{"candidate"},
			driveFishCandidates(t, dynamic, "myapp widget "),
		)
	})

	t.Run("nu", func(t *testing.T) {
		require.Empty(t, driveNuCandidates(t, flagOnly, "myapp "))
		require.Equal(t, []string{"+update"}, driveNuCandidates(t, flagOnly, "myapp +u"))
		// A quoted word compares by its value, with the cursor after the
		// closing quote.
		require.Equal(t, []string{"+update"}, driveNuCandidates(t, flagOnly, `myapp "+u"`))
		require.Equal(t, []string{"+update"}, driveNuCandidates(t, flagOnly, `myapp '+u'`))
		require.Empty(t, driveNuCandidates(t, flagOnly, "myapp -v "))
		// A tab separates words just like a space.
		require.Empty(t, driveNuCandidates(t, flagOnly, "myapp -v\t+u"))

		// A value flag named "sole" must not collide with the sole-args
		// completer.
		collide := genSoleArgs()
		collide.Specs = append(collide.Specs, complete.Spec{
			LongFlag: "sole", Terse: "Sole", HasArg: true, Values: []string{"alpha", "bravo"},
		})
		require.Equal(t, []string{"+update"}, driveNuCandidates(t, collide, "myapp +u"))
		require.Equal(t, []string{"alpha", "bravo"}, driveNuCandidates(t, collide, "myapp --sole "))
		require.Equal(t,
			[]string{"candidate"},
			driveNuCandidates(t, dynamic, "myapp "),
		)
		require.Equal(t,
			[]string{"+update", "+version"},
			driveNuCandidates(t, dynamic, "myapp +"),
		)
		require.Equal(t,
			[]string{"candidate"},
			driveNuCandidates(t, dynamic, "myapp widget "),
		)
	})
}

// drivePwshCandidates sources the PowerShell completion and returns the
// completion texts for line with the cursor at column cursor.
func drivePwshCandidates(t *testing.T, gen *complete.Generator, line string, cursor int) []string {
	t.Helper()
	pwsh := lookShell(t, "pwsh")
	dir, scriptPath, logPath := completionEnv(t, gen, "pwsh")
	// PowerShell dot-sources only files with a .ps1 extension.
	ps1Path := strings.TrimSuffix(scriptPath, filepath.Ext(scriptPath)) + ".ps1"
	require.NoError(t, os.Rename(scriptPath, ps1Path))
	scriptPath = ps1Path

	driver := strings.Join([]string{
		". " + shellQuote(scriptPath),
		"$r = TabExpansion2 -inputScript " + shellQuote(line) + " -cursorColumn " +
			strconv.Itoa(cursor),
		"$r.CompletionMatches | ForEach-Object { $_.CompletionText }",
	}, "\n")
	cmd := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-Command", driver)
	cmd.Env = shellEnv(dir, logPath)
	out, err := cmd.Output()
	require.NoError(t, err)

	var got []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			got = append(got, line)
		}
	}
	return got
}

// TestShellExec_PwshSoleArgsMidLine locks that PowerShell decides "first
// argument" from the cursor, so words after the cursor do not suppress sole
// arguments and words before it do. An empty word gets none, and the prefix
// match is ordinal: case-sensitive with no wildcards.
func TestShellExec_PwshSoleArgsMidLine(t *testing.T) {
	gen := genSoleArgs()
	require.Equal(t, []string{"--verbose", "-v"}, drivePwshCandidates(t, gen, "myapp ", 6))
	require.Empty(t, drivePwshCandidates(t, gen, "myapp +U", 8))
	// "?u" still reaches file completion, which may match a file such as
	// "nu" in the working directory, so only the sole argument is checked.
	require.NotContains(t, drivePwshCandidates(t, gen, "myapp ?u", 8), "+update")
	require.NotContains(t, drivePwshCandidates(t, gen, "myapp *", 7), "+update")
	require.Equal(t, []string{"+update"}, drivePwshCandidates(t, gen, "myapp +u", 8))
	require.Equal(t, []string{"+update"}, drivePwshCandidates(t, gen, "myapp +u --verbose", 8))
	require.Empty(t, drivePwshCandidates(t, gen, "myapp --verbose +u", 18))
}

// TestShellExec_BashSoleArgsInteractive drives the COMP_LINE path of the Bash
// word wrapper, which readline uses, including a cursor partway through the
// first word with another argument after it.
func TestShellExec_BashSoleArgsInteractive(t *testing.T) {
	tests := []struct {
		name  string
		line  string
		tail  string
		words []string
		cur   string
		want  string
	}{
		{
			name:  "end of line",
			line:  "myapp +u",
			words: []string{"myapp", "+u"},
			cur:   "+u",
			want:  "+update",
		},
		{
			name:  "mid-line",
			line:  "myapp +u",
			tail:  "pd --verbose",
			words: []string{"myapp", "+upd", "--verbose"},
			cur:   "+u",
			want:  "+update",
		},
		{
			name:  "second word",
			line:  "myapp --verbose +u",
			words: []string{"myapp", "--verbose", "+u"},
			cur:   "+u",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir, scriptPath, logPath := completionEnv(t, genSoleArgs(), "bash")
			quoted := make([]string, len(tc.words))
			for i, word := range tc.words {
				quoted[i] = shellQuote(word)
			}
			driver := strings.Join([]string{
				"source " + shellQuote(scriptPath),
				"COMP_LINE=" + shellQuote(tc.line+tc.tail),
				"COMP_POINT=" + strconv.Itoa(len(tc.line)),
				"COMP_WORDS=(" + strings.Join(quoted, " ") + ")",
				"COMP_CWORD=" + strconv.Itoa(strings.Count(tc.line, " ")),
				"_myapp myapp " + shellQuote(tc.cur) + " ''",
				`if ((${#COMPREPLY[@]})); then printf '%s\n' "${COMPREPLY[@]}"; fi`,
			}, "\n")
			cmd := exec.Command(lookShell(t, "bash"), "--norc", "-c", driver)
			cmd.Env = shellEnv(dir, logPath)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
			require.Equal(t, tc.want, strings.TrimSuffix(string(out), "\n"))
		})
	}
}

// TestShellExec_ZshSoleArgsStatus locks the root function's exit status with
// _describe and _arguments stubbed: a sole-argument match succeeds even when
// _arguments finds nothing, and otherwise the _arguments status stands. An
// empty or non-prefix word never reaches _describe.
func TestShellExec_ZshSoleArgsStatus(t *testing.T) {
	zsh := lookShell(t, "zsh")
	tests := []struct {
		name     string
		current  int
		prefix   string
		describe int
		want     string
	}{
		{name: "sole match", current: 2, prefix: "+u", describe: 0, want: "0"},
		{name: "no sole match", current: 2, prefix: "+u", describe: 1, want: "1"},
		{name: "empty word", current: 2, describe: 0, want: "1"},
		{name: "not a prefix", current: 2, prefix: "up", describe: 0, want: "1"},
		{name: "second word", current: 3, prefix: "+u", describe: 0, want: "1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir, scriptPath, logPath := completionEnv(t, genSoleArgs(), "zsh")
			driver := strings.Join([]string{
				"source " + shellQuote(scriptPath) + " 2>/dev/null",
				"_describe() { return " + strconv.Itoa(tc.describe) + "; }",
				"_arguments() { return 1; }",
				"words=(myapp '' '')",
				"CURRENT=" + strconv.Itoa(tc.current),
				"PREFIX=" + shellQuote(tc.prefix),
				"_myapp",
				"print -r -- $?",
			}, "\n")
			cmd := exec.Command(zsh, "-f", "-c", driver)
			cmd.Env = shellEnv(dir, logPath)
			out, err := cmd.Output()
			require.NoError(t, err)
			require.Equal(t, tc.want, strings.TrimSpace(string(out)))
		})
	}
}
