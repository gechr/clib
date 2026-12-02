package complete

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gechr/x/shell"
)

// Handler is called when a dynamic completion is requested.
// It receives the completion type, the detected shell name,
// and any preceding positional args passed from the shell.
type Handler func(shell, kind string, args []string)

// Action describes which completion action was requested.
type Action struct {
	Args                []string // preceding positional args from the shell
	Complete            string   // dynamic completion type (--@complete value)
	InstallCompletion   bool
	PrintCompletion     bool
	Shell               string // resolved shell name
	UnknownFlags        []string
	UninstallCompletion bool
}

// HandleAction dispatches the given completion action against gen.
// Returns true if an action was handled (caller should exit).
func HandleAction(a Action, gen *Generator, handler Handler, quiet bool) (bool, error) {
	if a.Complete != "" {
		if handler != nil {
			handler(a.Shell, a.Complete, a.Args)
		}
		return true, nil
	}
	if len(a.UnknownFlags) > 0 &&
		(a.InstallCompletion || a.UninstallCompletion || a.PrintCompletion) {
		if len(a.UnknownFlags) == 1 {
			return true, fmt.Errorf("unknown flag: %s", a.UnknownFlags[0])
		}
		return true, fmt.Errorf("unknown flags: %s", strings.Join(a.UnknownFlags, ", "))
	}
	if a.InstallCompletion {
		return true, gen.Install(a.Shell, quiet)
	}
	if a.UninstallCompletion {
		return true, gen.Uninstall(a.Shell, quiet)
	}
	if a.PrintCompletion {
		return true, gen.Print(os.Stdout, a.Shell)
	}
	return false, nil
}

// ApplyMeta populates spec fields from a FlagMeta's completion-related
// annotations (Complete, Extension, ValueHint, Terse, Enum).
func ApplyMeta(spec *Spec, meta *FlagMeta) {
	if meta.Repeatable {
		spec.Repeatable = true
	}
	if meta.IsCSV {
		spec.CommaList = true
	}
	if meta.Terse != "" {
		spec.Terse = meta.Terse
	}
	if len(meta.Enum) > 0 {
		if len(meta.EnumTerse) == len(meta.Enum) {
			spec.ValueDescs = make([]ValueDesc, len(meta.Enum))
			for i, v := range meta.Enum {
				spec.ValueDescs[i] = ValueDesc{Value: v, Desc: meta.EnumTerse[i]}
			}
		} else {
			spec.Values = meta.Enum
		}
		if meta.IsSlice || meta.IsCSV {
			spec.CommaList = true
		}
	}
	if meta.Extension != "" {
		spec.Extension = meta.Extension
	}
	if meta.ValueHint != "" {
		spec.ValueHint = meta.ValueHint
	}
	if meta.Complete != "" {
		predictor, commaList, staticValues := ParseCompleteTag(meta.Complete)
		if predictor != "" {
			spec.Dynamic = predictor
		}
		spec.CommaList = spec.CommaList || commaList
		if len(staticValues) > 0 {
			spec.Values = staticValues
		}
	}
	if meta.Order != "" {
		spec.Order = meta.Order
	}
}

// Spec describes a single flag for shell completion generation.
type Spec struct {
	CommaList  bool        // comma-separated multi-value (e.g. --columns)
	Dynamic    string      // dynamic completion type (e.g. "author" -> "<app> --@complete=author")
	Extension  string      // file extension filter for completion (e.g. "yaml" or "yaml,yml")
	Forward    bool        // forward this flag's value to dynamic completion handlers
	HasArg     bool        // flag takes a value
	Hidden     bool        // hidden from completions
	LongFlag   string      // e.g. "author" (no dashes)
	Order      Order       // completion ordering mode
	Persistent bool        // true if the flag remains available on descendant subcommands
	Repeatable bool        // keep offering the flag after earlier occurrences
	ShortFlag  string      // e.g. "a" (no dash)
	Terse      string      // very short description for tab completion
	ValueDescs []ValueDesc // static values with descriptions (takes precedence over Values)
	ValueHint  string      // value type hint: file, dir, command, user, host, url, email
	Values     []string    // static completion values (from enum)
}

// SubSpec describes a subcommand for shell completion generation.
type SubSpec struct {
	Aliases              []string // command aliases (e.g. ["up"] for "update")
	DynamicArgs          []string // per-position dynamic completion; final entry repeats for additional positional args
	HasMaxPositionalArgs bool
	MaxPositionalArgs    int
	Name                 string    // subcommand name (e.g. "bump")
	PathArgs             bool      // enable file completion for positional args
	Specs                []Spec    // subcommand-specific flag specs
	Subs                 []SubSpec // nested subcommands
	Terse                string    // short description for tab completion
}

// Value hint constants for completion.
const (
	HintCommand = "command"
	HintDir     = "dir"
	HintEmail   = "email"
	HintFile    = "file"
	HintHost    = "host"
	HintURL     = "url"
	HintUser    = "user"
)

// ValueDesc pairs a completion value with an optional description.
type ValueDesc struct {
	Value string
	Desc  string
}

// Generator generates shell completion scripts.
type Generator struct {
	shells               map[string]ShellFunc
	AppName              string
	DynamicArgs          []string // per-position dynamic completion; final entry repeats for additional positional args
	HasMaxPositionalArgs bool
	IncludeHidden        bool // offer hidden flags as completions instead of omitting them
	MaxPositionalArgs    int
	Order                Order
	// SoleArgs are literal words offered only as the first argument, for
	// arguments that must stand alone on the command line (e.g. "+update").
	// Each is offered only once the typed word is a non-empty prefix of it.
	SoleArgs []ValueDesc
	Specs    []Spec
	Subs     []SubSpec
}

// NewGenerator creates a Generator for the named application.
func NewGenerator(command string, opts ...Option) *Generator {
	g := &Generator{AppName: command}
	for _, opt := range opts {
		opt(g)
	}
	return g
}

// FromFlags populates completion specs from pre-inspected flag metadata.
func (g *Generator) FromFlags(flags []FlagMeta) *Generator {
	for _, f := range flags {
		g.Specs = append(g.Specs, SpecsFromFlagMeta(f)...)
	}
	return g
}

// SpecsFromFlagMeta expands a single FlagMeta into completion specs,
// including negated variants where applicable.
func SpecsFromFlagMeta(f FlagMeta) []Spec {
	if f.IsArg || f.Complete == "-" {
		return nil
	}

	longFlag := f.Name
	shortFlag := f.Short
	if f.HideLong {
		longFlag = ""
	}
	if f.HideShort {
		shortFlag = ""
	}

	spec := Spec{
		Extension:  f.Extension,
		Forward:    f.Forward,
		HasArg:     f.HasArg,
		Hidden:     f.Hidden && !f.CompleteWhenHidden,
		LongFlag:   longFlag,
		Order:      f.Order,
		Persistent: f.Persistent,
		ShortFlag:  shortFlag,
		Terse:      f.Desc(),
		ValueHint:  f.ValueHint,
	}
	ApplyMeta(&spec, &f)

	if f.Negatable && f.Name != "" {
		pos, neg := NegatableSpecs(spec, f.PositiveDesc, f.NegativeDesc, f.InversePrefix)
		return []Spec{pos, neg}
	}
	return []Spec{spec}
}

// negatableDescs returns the positive and negative descriptions for a negatable flag.
func negatableDescs(desc string) (string, string) {
	if desc == "" {
		return "", ""
	}
	for _, pair := range [][2]string{
		{"enable", "disable"},
		{"disable", "enable"},
		{"show", "hide"},
		{"hide", "show"},
	} {
		if after, ok := cutPrefixFold(desc, pair[0]+" "); ok {
			return desc, matchCase(desc[:len(pair[0])], pair[1]) + " " + after
		}
	}
	if after, ok := cutPrefixFold(desc, "toggle "); ok {
		return matchCase(desc[:6], "enable") + " " + after,
			matchCase(desc[:6], "disable") + " " + after
	}
	r, size := utf8.DecodeRuneInString(desc)
	return desc, "Disable " + string(unicode.ToLower(r)) + desc[size:]
}

// NegatableSpecs returns the positive and negative Spec pair for a negatable
// flag. It rewrites spec.Terse using automatic prefix detection (e.g.
// "Enable X" → "Disable X") and creates a --<inversePrefix><name> variant.
// An empty inversePrefix defaults to "no-".
// Explicit positiveDesc / negativeDesc override the auto-derived text.
func NegatableSpecs(spec Spec, positiveDesc, negativeDesc, inversePrefix string) (Spec, Spec) {
	if inversePrefix == "" {
		inversePrefix = "no-"
	}
	posDesc, negDesc := negatableDescs(spec.Terse)
	if positiveDesc != "" {
		posDesc = positiveDesc
	}
	if negativeDesc != "" {
		negDesc = negativeDesc
	}
	spec.Terse = posDesc
	negative := spec
	negative.CommaList = false
	negative.Dynamic = ""
	negative.Extension = ""
	negative.HasArg = false
	negative.LongFlag = inversePrefix + spec.LongFlag
	negative.ShortFlag = ""
	negative.Terse = negDesc
	negative.ValueDescs = nil
	negative.ValueHint = ""
	negative.Values = nil
	return spec, negative
}

// cutPrefixFold is like strings.CutPrefix but case-insensitive.
func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) {
		return s, false
	}
	if strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// matchCase returns repl with the same casing pattern as orig.
func matchCase(orig, repl string) string {
	if orig == "" || repl == "" {
		return repl
	}
	if orig == strings.ToUpper(orig) {
		return strings.ToUpper(repl)
	}
	r, _ := utf8.DecodeRuneInString(orig)
	if unicode.IsUpper(r) {
		replR, replSize := utf8.DecodeRuneInString(repl)
		return string(unicode.ToUpper(replR)) + repl[replSize:]
	}
	return repl
}

// ParseCompleteTag parses the complete struct tag value.
// Format: comma-separated parts of "predictor=<name>", "comma", and/or "values=<space-separated values>".
func ParseCompleteTag(tag string) (string, bool, []string) {
	var predictor string
	var comma bool
	var values []string
	for part := range strings.SplitSeq(tag, ",") {
		part = strings.TrimSpace(part)
		if after, ok := strings.CutPrefix(part, "predictor="); ok {
			predictor = after
		} else if part == "comma" {
			comma = true
		} else if after, ok := strings.CutPrefix(part, "values="); ok {
			values = strings.Fields(after)
		}
	}
	return predictor, comma, values
}

// ShellFunc generates a completion script for a given shell.
type ShellFunc func(g *Generator) (string, error)

var shellRegistry = map[string]ShellFunc{}

// RegisterShell registers a shell completion generator.
// Shell subpackages call this from init().
func RegisterShell(name string, fn ShellFunc) {
	shellRegistry[name] = fn
}

func builtInShellFunc(name string) (ShellFunc, bool) {
	switch name {
	case shell.Bash:
		return GenerateBash, true
	case shell.Fish:
		return GenerateFish, true
	case shell.Zsh:
		return GenerateZsh, true
	case shell.Pwsh:
		return GeneratePwsh, true
	case shell.Elvish:
		return GenerateElvish, true
	case shell.Nu:
		return GenerateNu, true
	default:
		return nil, false
	}
}

func resolveShellFunc(name string) (ShellFunc, bool) {
	if fn, ok := shellRegistry[name]; ok {
		return fn, true
	}
	return builtInShellFunc(name)
}

func supportedShells() string {
	names := []string{shell.Bash, shell.Zsh, shell.Fish, shell.Pwsh, shell.Elvish, shell.Nu}
	var custom []string
	for name := range shellRegistry {
		if !slices.Contains(names, name) {
			custom = append(custom, name)
		}
	}
	slices.Sort(custom)
	names = append(names, custom...)
	return strings.Join(names, ", ")
}

// SortVisibleSpecs returns non-hidden specs sorted by long flag name,
// falling back to short flag for short-only flags.
func SortVisibleSpecs(specs []Spec) []Spec {
	var result []Spec
	for _, s := range specs {
		if !s.Hidden {
			result = append(result, s)
		}
	}
	slices.SortStableFunc(result, func(a, b Spec) int {
		ak, bk := a.LongFlag, b.LongFlag
		if ak == "" {
			ak = a.ShortFlag
		}
		if bk == "" {
			bk = b.ShortFlag
		}
		return strings.Compare(ak, bk)
	})
	return result
}

func persistentSpecs(specs []Spec) []Spec {
	var result []Spec
	for _, spec := range specs {
		if spec.Persistent {
			result = append(result, spec)
		}
	}
	return result
}

func combineVisibleSpecs(specSets ...[]Spec) []Spec {
	total := 0
	for _, specs := range specSets {
		total += len(specs)
	}

	combined := make([]Spec, 0, total)
	for _, specs := range specSets {
		combined = append(combined, specs...)
	}
	return SortVisibleSpecs(combined)
}

func appendSpecs(specs ...[]Spec) []Spec {
	total := 0
	for _, group := range specs {
		total += len(group)
	}
	result := make([]Spec, 0, total)
	for _, group := range specs {
		result = append(result, group...)
	}
	return result
}

// forwardSpec describes a flag whose value should be forwarded to dynamic
// completion handlers as --LongFlag=<value> in the positional args.
type forwardSpec struct {
	LongFlag  string
	ShortFlag string
}

// forwardableSpecs returns the Forward-marked specs that have a value (HasArg).
func forwardableSpecs(specs []Spec) []forwardSpec {
	var result []forwardSpec
	for _, spec := range specs {
		if spec.Forward && spec.HasArg && spec.LongFlag != "" {
			result = append(result, forwardSpec{
				LongFlag:  spec.LongFlag,
				ShortFlag: spec.ShortFlag,
			})
		}
	}
	return result
}

// allForwardableSpecs returns the forwardable specs across the entire generator
// tree, deduplicated by long flag. Forwardable context flags are usually
// persistent/global, so a single command-line scan can collect them regardless
// of which subcommand the cursor sits in.
//
// A short flag that maps to more than one long flag across scopes (e.g. two
// sibling subcommands both using -p, one for --profile and one for --project)
// is ambiguous: a single global helper can't tell which subcommand's flag the
// short refers to, so forwarding it could misattribute the value. In that case
// the short alias is dropped from every entry; the long forms still forward
// unambiguously.
func allForwardableSpecs(g *Generator) []forwardSpec {
	seen := map[string]bool{}
	shortLongs := map[string]map[string]bool{}
	var result []forwardSpec
	var walk func(specs []Spec, subs []SubSpec)
	walk = func(specs []Spec, subs []SubSpec) {
		for _, fs := range forwardableSpecs(specs) {
			if fs.ShortFlag != "" {
				if shortLongs[fs.ShortFlag] == nil {
					shortLongs[fs.ShortFlag] = map[string]bool{}
				}
				shortLongs[fs.ShortFlag][fs.LongFlag] = true
			}
			if seen[fs.LongFlag] {
				continue
			}
			seen[fs.LongFlag] = true
			result = append(result, fs)
		}
		for _, sub := range subs {
			walk(sub.Specs, sub.Subs)
		}
	}
	walk(g.Specs, g.Subs)

	for i := range result {
		if s := result[i].ShortFlag; s != "" && len(shortLongs[s]) > 1 {
			result[i].ShortFlag = ""
		}
	}
	return result
}

// anySpecInTree reports whether pred matches any flag spec, or subPred any
// subcommand, anywhere in the (specs, subs) tree. Either predicate may be nil.
func anySpecInTree(
	specs []Spec, subs []SubSpec,
	pred func(Spec) bool, subPred func(SubSpec) bool,
) bool {
	if pred != nil && slices.ContainsFunc(specs, pred) {
		return true
	}
	for _, sub := range subs {
		if subPred != nil && subPred(sub) {
			return true
		}
		if anySpecInTree(sub.Specs, sub.Subs, pred, subPred) {
			return true
		}
	}
	return false
}

// hasValueFlag reports whether any flag in the tree takes a value, i.e.
// whether the script needs a prev-token value-completion switch.
func hasValueFlag(specs []Spec, subs []SubSpec) bool {
	return anySpecInTree(specs, subs, func(s Spec) bool { return s.HasArg }, nil)
}

// hasDynamicFlagValue reports whether any flag in the tree completes its value
// dynamically (spec.Dynamic). Used to decide whether a forwarded-flags helper
// is worth emitting.
func hasDynamicFlagValue(specs []Spec, subs []SubSpec) bool {
	return anySpecInTree(specs, subs, func(s Spec) bool { return s.Dynamic != "" }, nil)
}

// hasDynamicArgs reports whether the tree has any positional dynamic-args
// completion that forwards context to the handler.
func hasDynamicArgs(g *Generator) bool {
	return len(g.DynamicArgs) > 0 || anySpecInTree(nil, g.Subs, nil,
		func(sub SubSpec) bool { return len(sub.DynamicArgs) > 0 })
}

// forwardingActive reports whether g should emit a shared forwarded-flags
// helper: it needs forwardable specs and at least one dynamic completion
// (flag value or positional) that would consume them.
func forwardingActive(g *Generator) bool {
	if len(allForwardableSpecs(g)) == 0 {
		return false
	}
	return hasDynamicFlagValue(g.Specs, g.Subs) || hasDynamicArgs(g)
}

func argValuePatterns(specs []Spec) ([]string, []string) {
	var exact []string
	var equals []string
	for _, spec := range specs {
		if !spec.HasArg {
			continue
		}
		if spec.LongFlag != "" {
			exact = append(exact, "--"+spec.LongFlag)
			equals = append(equals, "--"+spec.LongFlag+"=*")
		}
		if spec.ShortFlag != "" {
			exact = append(exact, "-"+spec.ShortFlag)
			equals = append(equals, "-"+spec.ShortFlag+"=*")
		}
	}
	return exact, equals
}

// SortSubSpecs returns a copy of subs sorted by name.
func SortSubSpecs(subs []SubSpec) []SubSpec {
	sorted := slices.Clone(subs)
	slices.SortStableFunc(sorted, func(a, b SubSpec) int {
		return strings.Compare(a.Name, b.Name)
	})
	return sorted
}

// resolveHidden returns a generator whose spec tree reflects the IncludeHidden
// setting, applied once before script generation. When IncludeHidden is false,
// hidden specs are removed entirely so no generation logic (display or helpers)
// observes them - identical to omitting hidden flags. When true, hidden specs
// are unhidden so they are emitted as ordinary completions.
//
// Specs marked visible via a per-flag complete-hidden opt-in are already
// Hidden:false by the time they reach here, so they survive regardless.
func (g *Generator) resolveHidden() *Generator {
	ng := *g
	ng.Specs = resolveHiddenSpecs(g.Specs, g.IncludeHidden)
	ng.Subs = resolveHiddenSubs(g.Subs, g.IncludeHidden)
	return &ng
}

func resolveHiddenSpecs(specs []Spec, includeHidden bool) []Spec {
	out := make([]Spec, 0, len(specs))
	for _, s := range specs {
		if s.Hidden {
			if !includeHidden {
				continue
			}
			s.Hidden = false
		}
		out = append(out, s)
	}
	return out
}

func resolveHiddenSubs(subs []SubSpec, includeHidden bool) []SubSpec {
	if len(subs) == 0 {
		return subs
	}
	out := make([]SubSpec, len(subs))
	for i, sub := range subs {
		sub.Specs = resolveHiddenSpecs(sub.Specs, includeHidden)
		sub.Subs = resolveHiddenSubs(sub.Subs, includeHidden)
		out[i] = sub
	}
	return out
}

// Print writes the completion script for the given shell to w.
// An empty shell defaults to fish.
func (g *Generator) Print(w io.Writer, sh string) error {
	if sh == "" {
		sh = shell.Fish
	}
	fn, ok := g.shells[sh]
	if !ok {
		fn, ok = resolveShellFunc(sh)
	}
	if !ok {
		return fmt.Errorf("unsupported shell %q (supported: %s)", sh, supportedShells())
	}
	g = g.resolveHidden()
	script, err := fn(g)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, script)
	return err
}

// Install writes the completion script to the appropriate shell config directory.
// An empty shell defaults to fish.
func (g *Generator) Install(sh string, quiet bool) error {
	if sh == "" {
		sh = shell.Fish
	}

	var buf strings.Builder
	if err := g.Print(&buf, sh); err != nil {
		return err
	}

	path, err := g.completionFile(sh)
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", dir, err)
	}

	if err := os.WriteFile(path, []byte(buf.String()), 0o600); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}

	if !quiet {
		fmt.Fprintf(os.Stderr, "Completion installed to %s\n", path)
	}
	return nil
}

// Uninstall removes the completion script for the given shell.
// An empty shell defaults to fish.
func (g *Generator) Uninstall(sh string, quiet bool) error {
	if sh == "" {
		sh = shell.Fish
	}

	path, err := g.completionFile(sh)
	if err != nil {
		return err
	}

	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if !quiet {
				fmt.Fprintf(os.Stderr, "No completion found (file %s does not exist)\n", path)
			}
			return nil
		}
		return fmt.Errorf("failed to remove %s: %w", path, err)
	}
	if !quiet {
		fmt.Fprintf(os.Stderr, "Completion removed from %s\n", path)
	}
	return nil
}

func (g *Generator) completionFile(sh string) (string, error) {
	// PowerShell has no drop-in completions directory the way bash/zsh/fish do,
	// so x/shell doesn't map a path for it. Place the script under the
	// PowerShell config directory; the user dot-sources it from their profile.
	if sh == shell.Pwsh {
		dir, err := shell.ConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "powershell", "completions", g.AppName+".ps1"), nil
	}
	// Elvish loads library modules from its config dir; place the script under
	// lib/completions so the user activates it with `use completions/<app>`.
	if sh == shell.Elvish {
		dir, err := shell.ConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "elvish", "lib", "completions", g.AppName+".elv"), nil
	}
	return shell.CompletionFile(g.AppName, sh)
}
