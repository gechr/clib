package complete

import (
	"fmt"
	"strings"

	xstrings "github.com/gechr/x/strings"
)

const zshDefaultCompleter = "_default"

// GenerateZsh generates a zsh shell completion script.
func GenerateZsh(g *Generator) (string, error) {
	if err := ValidateGenerator(g); err != nil {
		return "", err
	}

	var sb strings.Builder
	funcName := zshFuncName(g.AppName)
	rootSpecs := SortVisibleSpecs(g.Specs)
	inheritedSpecs := persistentSpecs(g.Specs)
	sortedSubs := SortSubSpecs(g.Subs)

	fmt.Fprintf(&sb, `#compdef %[1]s

autoload -U is-at-least

_%[2]s() {
    typeset -A opt_args
    typeset -a _arguments_options
    local ret=1

    if is-at-least 5.2; then
        _arguments_options=(-s -S -C)
    else
        _arguments_options=(-s -C)
    fi

    local context curcontext="$curcontext" state line
`, g.AppName, funcName)

	if fwdFn := zshForwardHelperName(g); fwdFn != "" {
		// Collect forwardable context flags once; dynamic value completions
		// pass them to the handler via "${__fwd[@]}".
		fmt.Fprintf(&sb, "    local -a __fwd=()\n    %s\n", fwdFn)
	}

	zshWriteSoleArgs(&sb, g.SoleArgs)

	if len(sortedSubs) > 0 {
		zshWriteArguments(
			g,
			&sb,
			rootSpecs,
			false,
			g.DynamicArgs,
			g.HasMaxPositionalArgs,
			g.MaxPositionalArgs,
			funcName,
			g.AppName,
			"    ",
		)
		zshWriteSubcommandCase(g, &sb, sortedSubs, inheritedSpecs, funcName, g.AppName, "    ")
	} else {
		zshWriteArguments(
			g,
			&sb,
			rootSpecs,
			false,
			g.DynamicArgs,
			g.HasMaxPositionalArgs,
			g.MaxPositionalArgs,
			"",
			"",
			"    ",
		)
	}

	zshWriteSoleArgsReturn(&sb, g.SoleArgs)
	fmt.Fprint(&sb, "}\n")

	if fwdFn := zshForwardHelperName(g); fwdFn != "" {
		zshWriteForwardedFlagsHelper(&sb, fwdFn, allForwardableSpecs(g))
	}

	if len(sortedSubs) > 0 {
		zshWriteDescribeTree(&sb, sortedSubs, funcName, g.AppName)
	}

	fmt.Fprintf(&sb, `
if [ "$funcstack[1]" = "_%[1]s" ]; then
    _%[1]s "$@"
else
    compdef _%[1]s %[2]s
fi
`, funcName, g.AppName)

	return sb.String(), nil
}

func zshWriteArguments(
	g *Generator,
	sb *strings.Builder,
	specs []Spec,
	pathArgs bool,
	dynamicArgs []string,
	hasMaxPositionalArgs bool,
	maxPositionalArgs int,
	funcName, stateName, indent string,
) {
	fmt.Fprintf(sb, "%s_arguments \"${_arguments_options[@]}\" : \\\n", indent)

	specIndent := indent + "    "
	for _, spec := range specs {
		zshWriteSpec(g, sb, spec, specIndent)
	}

	switch {
	case funcName != "":
		fmt.Fprintf(
			sb,
			"%[1]s':: :_%[2]s_commands' \\\n%[1]s'*::: :->%[3]s' \\\n",
			specIndent,
			funcName,
			stateName,
		)
	case pathArgs:
		if hasMaxPositionalArgs {
			for i := range maxPositionalArgs {
				fmt.Fprintf(sb, "%s'%d:file:_files' \\\n", specIndent, i+1)
			}
		} else {
			fmt.Fprintf(sb, "%s'*:file:_files' \\\n", specIndent)
		}
	case len(dynamicArgs) > 0:
		limit := len(dynamicArgs)
		if hasMaxPositionalArgs && maxPositionalArgs < limit {
			limit = maxPositionalArgs
		}
		for i := range limit {
			fmt.Fprintf(sb, "%s'%d: :->dyn_%d' \\\n", specIndent, i+1, i+1)
		}
		if !hasMaxPositionalArgs {
			fmt.Fprintf(sb, "%s'*: :->dyn_rest' \\\n", specIndent)
		}
	}

	fmt.Fprintf(sb, "%s&& ret=0\n", indent)

	if funcName == "" && !pathArgs && len(dynamicArgs) > 0 {
		zshWriteDynamicArgsCases(
			g,
			sb,
			specs,
			dynamicArgs,
			hasMaxPositionalArgs,
			maxPositionalArgs,
			indent,
		)
	}
}

func zshWriteDynamicArgsCases(
	g *Generator,
	sb *strings.Builder,
	specs []Spec,
	dynamicArgs []string,
	hasMaxPositionalArgs bool,
	maxPositionalArgs int,
	indent string,
) {
	inner := indent + "    "
	// Forwardable flags are classified as ordinary value flags so they are
	// skipped rather than collected as positionals; forwarded context lives in
	// __fwd and is passed separately to the handler.
	exact, equals := argValuePatterns(specs)
	fmt.Fprintf(sb, "\n%scase $state in\n", indent)
	limit := len(dynamicArgs)
	if hasMaxPositionalArgs && maxPositionalArgs < limit {
		limit = maxPositionalArgs
	}
	for i := range limit {
		da := dynamicArgs[i]
		fmt.Fprintf(sb, "%s(dyn_%d)\n", indent, i+1)
		zshWriteDynTokenParser(sb, inner, exact, equals)
		fmt.Fprintf(sb, "%slocal -a items\n", inner)
		fmt.Fprintf(sb, "%sitems=(${(f)\"%s\"})\n", inner, zshDynamicArgsExpr(g, da, i == 0))
		fmt.Fprintf(sb, "%scompadd -a items\n", inner)
		fmt.Fprintf(sb, "%s;;\n", indent)
	}
	if !hasMaxPositionalArgs {
		fmt.Fprintf(sb, "%s(dyn_rest)\n", indent)
		zshWriteDynTokenParser(sb, inner, exact, equals)
		fmt.Fprintf(sb, "%slocal -a items\n", inner)
		fmt.Fprintf(
			sb,
			"%sitems=(${(f)\"%s\"})\n",
			inner,
			zshDynamicArgsExpr(g, dynamicArgs[len(dynamicArgs)-1], false),
		)
		fmt.Fprintf(sb, "%scompadd -a items\n", inner)
		fmt.Fprintf(sb, "%s;;\n", indent)
	}
	fmt.Fprintf(sb, "%sesac\n", indent)
}

// zshDynamicArgsExpr builds the handler command substitution for a positional
// dynamic completion slot. first==true means no preceding positionals; when
// forwarding is active, collected context flags precede the real positionals.
func zshDynamicArgsExpr(g *Generator, da string, first bool) string {
	forward := zshForwardHelperName(g) != ""
	switch {
	case forward && first:
		return fmt.Sprintf(
			`$(%s --%s=%s -- "${__fwd[@]}" 2>/dev/null)`,
			g.AppName,
			FlagComplete,
			da,
		)
	case forward:
		return fmt.Sprintf(
			`$(%s --%s=%s -- "${__fwd[@]}" "${__pos[@]}" 2>/dev/null)`,
			g.AppName,
			FlagComplete,
			da,
		)
	case first:
		return fmt.Sprintf("$(%s --%s=%s 2>/dev/null)", g.AppName, FlagComplete, da)
	default:
		return fmt.Sprintf(
			`$(%s --%s=%s -- "${__pos[@]}" 2>/dev/null)`,
			g.AppName,
			FlagComplete,
			da,
		)
	}
}

func zshWriteDynTokenParser(
	sb *strings.Builder,
	inner string,
	exact, equals []string,
) {
	fmt.Fprintf(sb, "%slocal -a __pos=()\n", inner)
	fmt.Fprintf(sb, "%slocal __skip_next=0\n", inner)
	fmt.Fprintf(sb, "%slocal __after_dd=0\n", inner)
	fmt.Fprintf(sb, "%slocal token\n", inner)
	fmt.Fprintf(sb, "%sfor ((i=2; i<CURRENT; i++)); do\n", inner)
	fmt.Fprintf(sb, "%s    token=${words[i]}\n", inner)
	fmt.Fprintf(sb, "%s    if (( __after_dd )); then\n", inner)
	fmt.Fprintf(sb, "%s        __pos+=(\"$token\")\n", inner)
	fmt.Fprintf(sb, "%s        continue\n", inner)
	fmt.Fprintf(sb, "%s    fi\n", inner)
	fmt.Fprintf(sb, "%s    if (( __skip_next )); then\n", inner)
	fmt.Fprintf(sb, "%s        __skip_next=0\n", inner)
	fmt.Fprintf(sb, "%s        continue\n", inner)
	fmt.Fprintf(sb, "%s    fi\n", inner)
	fmt.Fprintf(sb, "%s    if [[ $token == -- ]]; then\n", inner)
	fmt.Fprintf(sb, "%s        __after_dd=1\n", inner)
	fmt.Fprintf(sb, "%s        continue\n", inner)
	fmt.Fprintf(sb, "%s    fi\n", inner)
	fmt.Fprintf(sb, "%s    case $token in\n", inner)
	if len(exact) > 0 {
		fmt.Fprintf(
			sb,
			"%s        (%s)\n%s            __skip_next=1\n%s            ;;\n",
			inner,
			strings.Join(exact, "|"),
			inner,
			inner,
		)
	}
	if len(equals) > 0 {
		fmt.Fprintf(
			sb,
			"%s        (%s)\n%s            ;;\n",
			inner,
			strings.Join(equals, "|"),
			inner,
		)
	}
	fmt.Fprintf(sb, "%s        (-*)\n%s            ;;\n", inner, inner)
	fmt.Fprintf(
		sb,
		"%s        (*)\n%s            __pos+=(\"$token\")\n%s            ;;\n",
		inner,
		inner,
		inner,
	)
	fmt.Fprintf(sb, "%s    esac\n", inner)
	fmt.Fprintf(sb, "%sdone\n", inner)
}

func zshWriteSpec(g *Generator, sb *strings.Builder, spec Spec, indent string) {
	help := zshEscapeHelp(spec.Terse)
	excl := zshExclusion(spec)

	if !spec.HasArg {
		if spec.ShortFlag != "" {
			fmt.Fprintf(sb, "%s'%s-%s[%s]' \\\n", indent, excl, spec.ShortFlag, help)
		}
		if spec.LongFlag != "" {
			fmt.Fprintf(sb, "%s'%s--%s[%s]' \\\n", indent, excl, spec.LongFlag, help)
		}
		return
	}

	completer := zshCompleter(g, spec)
	valueName := " "
	if spec.Dynamic != "" || len(spec.Values) > 0 || len(spec.ValueDescs) > 0 ||
		spec.Extension != "" ||
		spec.ValueHint != "" {
		valueName = spec.LongFlag
		if valueName == "" {
			valueName = spec.ShortFlag
		}
	}

	if spec.ShortFlag != "" {
		fmt.Fprintf(
			sb,
			"%s'%s-%s+[%s]:%s:%s' \\\n",
			indent,
			excl,
			spec.ShortFlag,
			help,
			valueName,
			completer,
		)
	}
	if spec.LongFlag != "" {
		fmt.Fprintf(
			sb,
			"%s'%s--%s=[%s]:%s:%s' \\\n",
			indent,
			excl,
			spec.LongFlag,
			help,
			valueName,
			completer,
		)
	}
}

func zshCompleter(g *Generator, spec Spec) string {
	switch {
	case spec.CommaList && spec.Dynamic != "":
		return zshDynamicSequenceAction(g, spec.Dynamic)
	case spec.CommaList && len(spec.Values) > 0:
		escaped := make([]string, len(spec.Values))
		for i, v := range spec.Values {
			escaped[i] = zshEscapeValue(v)
		}
		return "{_sequence compadd - " + strings.Join(escaped, " ") + "}"
	case spec.Dynamic != "":
		return zshDynamicValuesAction(g, spec.Dynamic)
	case len(spec.ValueDescs) > 0:
		var parts []string
		for _, vd := range spec.ValueDescs {
			if vd.Desc != "" {
				parts = append(parts, zshEscapeValue(vd.Value)+`\:`+zshEscapeValue(vd.Desc))
			} else {
				parts = append(parts, zshEscapeValue(vd.Value))
			}
		}
		return "((" + strings.Join(parts, " ") + "))"
	case len(spec.Values) > 0:
		escaped := make([]string, len(spec.Values))
		for i, v := range spec.Values {
			escaped[i] = zshEscapeValue(v)
		}
		return "(" + strings.Join(escaped, " ") + ")"
	case spec.Extension != "":
		return `_files -g "` + zshExtGlob(spec.Extension) + `"`
	case spec.ValueHint != "":
		return zshHintCompleter(spec.ValueHint)
	default:
		return zshDefaultCompleter
	}
}

func zshDynamicValuesAction(g *Generator, predictor string) string {
	return `{ local -a items; items=(${(f)"` +
		zshDynamicExpr(g, predictor) +
		`"}); compadd -a items }`
}

func zshDynamicSequenceAction(g *Generator, predictor string) string {
	return `{ local -a items; items=(${(f)"` +
		zshDynamicExpr(g, predictor) +
		`"}); _sequence compadd - "${(@)items}" }`
}

// zshForwardHelperName returns the name of the shared forwarded-flags helper
// for g, or "" when no flag-value dynamic completion would consume it.
func zshForwardHelperName(g *Generator) string {
	if !forwardingActive(g) {
		return ""
	}
	return "_" + zshFuncName(g.AppName) + "_forwarded_flags"
}

// zshDynamicExpr returns the command substitution that produces dynamic flag
// completions, forwarding collected context flags when forwarding is active.
func zshDynamicExpr(g *Generator, predictor string) string {
	if zshForwardHelperName(g) != "" {
		return fmt.Sprintf(
			`$(%s --%s=%s -- "${__fwd[@]}" 2>/dev/null)`,
			g.AppName,
			FlagComplete,
			predictor,
		)
	}
	return fmt.Sprintf("$(%s --%s=%s)", g.AppName, FlagComplete, predictor)
}

// zshWriteForwardedFlagsHelper emits a function that scans the command line and
// populates __fwd with each forwardable context flag as --name=value.
func zshWriteForwardedFlagsHelper(sb *strings.Builder, helperName string, fwd []forwardSpec) {
	fmt.Fprintf(sb, "\n%s() {\n", helperName)
	fmt.Fprint(sb, "    local __skip_next=0 __fwd_name=\"\" token i\n")
	fmt.Fprint(sb, "    __fwd=()\n")
	fmt.Fprint(sb, "    for ((i=2; i<CURRENT; i++)); do\n")
	fmt.Fprint(sb, "        token=${words[i]}\n")
	fmt.Fprint(sb, "        if (( __skip_next )); then\n")
	fmt.Fprint(sb, "            if [[ -n \"${__fwd_name}\" ]]; then\n")
	fmt.Fprint(sb, "                __fwd+=(\"--${__fwd_name}=${token}\")\n")
	fmt.Fprint(sb, "                __fwd_name=\"\"\n")
	fmt.Fprint(sb, "            fi\n")
	fmt.Fprint(sb, "            __skip_next=0\n")
	fmt.Fprint(sb, "            continue\n")
	fmt.Fprint(sb, "        fi\n")
	fmt.Fprint(sb, "        if [[ $token == -- ]]; then\n")
	fmt.Fprint(sb, "            break\n")
	fmt.Fprint(sb, "        fi\n")
	fmt.Fprint(sb, "        case $token in\n")
	for _, f := range fwd {
		var patterns []string
		if f.LongFlag != "" {
			patterns = append(patterns, "--"+f.LongFlag)
		}
		if f.ShortFlag != "" {
			patterns = append(patterns, "-"+f.ShortFlag)
		}
		fmt.Fprintf(
			sb,
			"            (%s)\n                __skip_next=1\n                __fwd_name=%q\n                ;;\n",
			strings.Join(patterns, "|"),
			f.LongFlag,
		)
		if f.ShortFlag != "" && f.LongFlag != "" {
			fmt.Fprintf(
				sb,
				"            (--%s=*)\n                __fwd+=(\"$token\")\n                ;;\n",
				f.LongFlag,
			)
			fmt.Fprintf(
				sb,
				"            (-%s=*)\n                __fwd+=(\"--%s=${token#-%s=}\")\n                ;;\n",
				f.ShortFlag,
				f.LongFlag,
				f.ShortFlag,
			)
		} else if f.LongFlag != "" {
			fmt.Fprintf(
				sb,
				"            (--%s=*)\n                __fwd+=(\"$token\")\n                ;;\n",
				f.LongFlag,
			)
		}
	}
	fmt.Fprint(sb, "            (*)\n                ;;\n        esac\n    done\n")
	fmt.Fprint(sb, "}\n")
}

func zshWriteSubcommandCase(
	g *Generator,
	sb *strings.Builder,
	subs []SubSpec,
	inheritedSpecs []Spec,
	parentFuncName, stateName, indent string,
) {
	inner := indent + "    "
	fmt.Fprintf(sb, `
%[1]scase $state in
%[1]s(%[2]s)
%[3]swords=($line[1] "${words[@]}")
%[3]s(( CURRENT += 1 ))
%[3]scurcontext="${curcontext%%%%:*:*}:%[2]s-command-$line[1]:"
%[3]scase $line[1] in
`, indent, stateName, inner)

	for _, sub := range subs {
		names := append([]string{sub.Name}, sub.Aliases...)
		pattern := strings.Join(names, "|")

		caseIndent := inner + "    "
		bodyIndent := caseIndent + "    "
		fmt.Fprintf(sb, "%s(%s)\n", caseIndent, pattern)

		allSpecs := combineVisibleSpecs(inheritedSpecs, sub.Specs)
		nextInherited := appendSpecs(inheritedSpecs, persistentSpecs(sub.Specs))
		sortedChildSubs := SortSubSpecs(sub.Subs)
		childFuncName := parentFuncName + "__" + zshFuncName(sub.Name)

		if len(sortedChildSubs) > 0 {
			zshWriteArguments(
				g,
				sb,
				allSpecs,
				false,
				nil,
				false,
				0,
				childFuncName,
				sub.Name,
				bodyIndent,
			)
			zshWriteSubcommandCase(
				g,
				sb,
				sortedChildSubs,
				nextInherited,
				childFuncName,
				sub.Name,
				bodyIndent,
			)
		} else {
			zshWriteArguments(
				g,
				sb,
				allSpecs,
				sub.PathArgs,
				sub.DynamicArgs,
				sub.HasMaxPositionalArgs,
				sub.MaxPositionalArgs,
				"",
				"",
				bodyIndent,
			)
		}

		fmt.Fprintf(sb, "%s;;\n", caseIndent)
	}

	fmt.Fprintf(sb, "%[1]sesac\n%[2]s;;\n%[2]sesac\n", inner, indent)
}

func zshWriteDescribeTree(
	sb *strings.Builder,
	subs []SubSpec,
	funcName, displayName string,
) {
	zshWriteDescribeFunc(sb, subs, funcName, displayName)

	for _, sub := range subs {
		if len(sub.Subs) == 0 {
			continue
		}

		childFuncName := funcName + "__" + zshFuncName(sub.Name)
		childDisplayName := displayName + " " + sub.Name
		zshWriteDescribeTree(sb, SortSubSpecs(sub.Subs), childFuncName, childDisplayName)
	}
}

func zshWriteDescribeFunc(sb *strings.Builder, subs []SubSpec, funcName, displayName string) {
	fmt.Fprintf(
		sb,
		"\n(( $+functions[_%[1]s_commands] )) ||\n_%[1]s_commands() {\n    local commands; commands=(\n",
		funcName,
	)

	for _, sub := range subs {
		fmt.Fprintf(sb, "        '%s:%s' \\\n", sub.Name, zshEscapeHelp(sub.Terse))
	}

	fmt.Fprintf(
		sb,
		"    )\n    _describe -t commands '%s commands' commands \"$@\"\n}\n",
		displayName,
	)
}

func zshFuncName(name string) string {
	return strings.ReplaceAll(name, "-", "_")
}

func zshExclusion(spec Spec) string {
	if spec.Repeatable {
		return "*"
	}
	if spec.ShortFlag != "" && spec.LongFlag != "" {
		return fmt.Sprintf("(-%s --%s)", spec.ShortFlag, spec.LongFlag)
	}
	return ""
}

func zshHintCompleter(hint string) string {
	switch hint {
	case HintFile:
		return "_files"
	case HintDir:
		return "_files -/"
	case HintCommand:
		return "_command_names -e"
	case HintUser:
		return "_users"
	case HintHost:
		return "_hosts"
	case HintURL:
		return "_urls"
	case HintEmail:
		return "_email_addresses"
	default:
		return zshDefaultCompleter
	}
}

func zshEscapeHelp(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `'\''`)
	s = strings.ReplaceAll(s, `[`, `\[`)
	s = strings.ReplaceAll(s, `]`, `\]`)
	s = strings.ReplaceAll(s, `:`, `\:`)
	s = strings.ReplaceAll(s, `$`, `\$`)
	s = strings.ReplaceAll(s, "`", "\\`")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func zshEscapeValue(s string) string {
	s = zshEscapeHelp(s)
	s = strings.ReplaceAll(s, `(`, `\(`)
	s = strings.ReplaceAll(s, `)`, `\)`)
	s = strings.ReplaceAll(s, ` `, `\ `)
	return s
}

func zshExtGlob(ext string) string {
	if !strings.Contains(ext, ",") {
		return "*." + ext
	}
	return "*.{" + ext + "}"
}

// zshWriteSoleArgs offers each sole argument when completing the first word,
// alongside whatever _arguments contributes for that position. It offers one
// only once the word is a non-empty prefix of it, so pressing tab after the
// command name never inserts one. The quoted "$PREFIX" in the pattern matches
// literally, and the check runs before any matcher-list can widen the match.
// CURRENT is checked here, before _arguments rewrites it for subcommand
// arguments.
func zshWriteSoleArgs(sb *strings.Builder, soleArgs []ValueDesc) {
	if len(soleArgs) == 0 {
		return
	}
	sb.WriteString("    local __sole_matched=0\n")
	sb.WriteString("    if (( CURRENT == 2 )) && [[ -n $PREFIX ]]; then\n")
	sb.WriteString("        local -a __sole_args=()\n")
	for _, sa := range soleArgs {
		entry := zshEscapeHelp(sa.Value)
		if !xstrings.IsBlank(sa.Desc) {
			entry += ":" + zshEscapeHelp(sa.Desc)
		}
		fmt.Fprintf(
			sb,
			"        [[ '%s' == \"$PREFIX\"* ]] && __sole_args+=('%s')\n",
			sa.Value,
			entry,
		)
	}
	sb.WriteString("        (( ${#__sole_args} )) &&\n")
	sb.WriteString(
		"            _describe -t sole-args 'arguments' __sole_args && __sole_matched=1\n",
	)
	sb.WriteString("    fi\n")
}

// zshWriteSoleArgsReturn ends the root function with success when a sole
// argument matched, even if _arguments found nothing (as on a flag-only CLI).
// A failure status would otherwise let later completers run on top of the
// sole-argument match. Without a match, the function's existing status stands.
func zshWriteSoleArgsReturn(sb *strings.Builder, soleArgs []ValueDesc) {
	if len(soleArgs) == 0 {
		return
	}
	sb.WriteString("    local __status=$?\n")
	sb.WriteString("    (( __sole_matched )) && return 0\n")
	sb.WriteString("    return __status\n")
}
