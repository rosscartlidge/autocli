package completionflags

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Execute parses arguments and runs the handler, using os.Stdin/Stdout/Stderr
// + context.Background() + nil State for any handler context it builds. This
// is the bash-CLI entrypoint; embedded callers should use ExecuteWith.
func (cmd *Command) Execute(args []string) error {
	return cmd.ExecuteWith(args, nil)
}

// ExecuteWith parses arguments and runs the handler against the supplied
// base Context. Help/man/completion-script output goes to base.Stdout()
// instead of os.Stdout; the same base.Stdin/Stdout/Stderr/Ctx/State values
// are propagated into the handler's parsed Context so handlers see a single
// coherent IO environment.
//
// Pass nil to use defaults (equivalent to Execute). Pass a *Context built
// with SetStdout/SetState/SetCtx/etc. to drive autocli from a readline
// loop, an SSH service console, or a unit test capturing output to a
// bytes.Buffer.
func (cmd *Command) ExecuteWith(args []string, base *Context) error {
	if base == nil {
		base = &Context{}
	}

	// Check for special flags first (before subcommand parsing)
	if len(args) > 0 {
		switch args[0] {
		case "-help", "--help", "-h":
			fmt.Fprintln(base.Stdout(), cmd.GenerateHelp())
			return nil
		case "-man":
			fmt.Fprintln(base.Stdout(), cmd.GenerateManPage())
			return nil
		case "-complete":
			if len(args) < 2 {
				return fmt.Errorf("-complete requires position argument")
			}
			return cmd.handleCompletionTo(args[1:], base.Stdout())
		case "-help-at":
			if len(args) < 2 {
				return fmt.Errorf("-help-at requires position argument")
			}
			return cmd.handleHelpAtTo(args[1:], base.Stdout())
		case "-completion-script":
			shell := "bash"
			if len(args) > 1 {
				shell = args[1]
			}
			switch shell {
			case "bash":
				fmt.Fprint(base.Stdout(), cmd.GenerateCompletionScript())
			case "zsh":
				fmt.Fprint(base.Stdout(), cmd.GenerateZshCompletionScript())
			default:
				return fmt.Errorf("-completion-script: unknown shell %q (bash, zsh)", shell)
			}
			return nil
		case "-spec-json":
			return cmd.WriteSpecJSON(base.Stdout())
		}
	}

	// Parse root global flags
	rootGlobalFlags, remaining, err := cmd.parseRootGlobalFlags(args)
	if err != nil {
		return err
	}

	// Walk down the subcommand tree as far as possible
	if len(remaining) > 0 && cmd.hasSubcommand(remaining[0]) {
		path := []string{}
		currentSubcommands := cmd.subcommands
		var leafSubcmd *Subcommand
		argIndex := 0

		// Walk the tree
		for argIndex < len(remaining) {
			subcommandName := remaining[argIndex]
			subcmd := currentSubcommands[subcommandName]

			if subcmd == nil {
				// Not a subcommand at this level - stop walking
				break
			}

			// Found a subcommand
			path = append(path, subcommandName)
			leafSubcmd = subcmd
			argIndex++

			// Check for help flags immediately after this subcommand. The
			// parent prefix is the full path so far MINUS this subcommand, so
			// e.g. `ssql to table -help` renders "ssql to table", not
			// "ssql table".
			if argIndex < len(remaining) {
				parent := helpParent(cmd.name, path)
				switch remaining[argIndex] {
				case "-help", "--help", "-h":
					fmt.Fprintln(base.Stdout(), subcmd.GenerateHelp(parent))
					return nil
				case "-man":
					fmt.Fprintln(base.Stdout(), subcmd.GenerateManPage(parent))
					return nil
				}
			}

			// Move to nested subcommands (if any)
			if subcmd.Subcommands != nil {
				currentSubcommands = subcmd.Subcommands
			} else {
				// No more nested subcommands - this is the leaf
				break
			}
		}

		// We have a subcommand (possibly nested)
		if leafSubcmd != nil {
			// Check if this is an intermediate node with no handler
			if leafSubcmd.Handler == nil && len(leafSubcmd.Subcommands) > 0 {
				// Intermediate node with no handler - show help (full parent path)
				fmt.Fprintln(base.Stdout(), leafSubcmd.GenerateHelp(helpParent(cmd.name, path)))
				return nil
			}

			// Ensure handler exists
			if leafSubcmd.Handler == nil {
				return fmt.Errorf("subcommand %q has no handler", strings.Join(path, " "))
			}

			// Parse subcommand arguments (everything after the subcommand path)
			ctx, err := cmd.parseSubcommand(leafSubcmd, rootGlobalFlags, remaining[argIndex:])
			if err != nil {
				return err
			}

			ctx.SubcommandPath = path
			inheritFromBase(ctx, base)

			// Validate
			if err := cmd.validateSubcommand(leafSubcmd, ctx); err != nil {
				return err
			}

			// Execute subcommand handler
			return leafSubcmd.Handler(ctx)
		}
	}

	// No subcommand. Two cases:
	//   1) args[0] looks like a subcommand attempt (not a flag, has
	//      content) and there's no root handler → unknown command.
	//      Return ErrUnknownCommand so callers can react (embedded
	//      shells, structured logs, exit code), per the CLAUDE.md
	//      "fail loudly on invalid input" rule. The bash CLI
	//      entry-point catches this and falls back to printing help
	//      (the previous behaviour, preserved for backwards compat).
	//   2) Either no args at all, or args is just flags, or there is
	//      a root handler → fall through to existing paths.
	if cmd.looksLikeUnknownCommand(remaining) {
		return ErrUnknownCommand(remaining[0])
	}

	if cmd.handler == nil {
		// Bare `myapp` or `myapp -globalflag` with no root handler
		// → show help, same as before.
		fmt.Fprintln(base.Stdout(), cmd.GenerateHelp())
		return nil
	}

	// Parse into clauses (standard parsing)
	ctx, err := cmd.Parse(args)
	if err != nil {
		return err
	}

	inheritFromBase(ctx, base)

	// Validate
	if err := cmd.validate(ctx); err != nil {
		return err
	}

	// Execute handler
	return cmd.handler(ctx)
}

// inheritFromBase copies IO+State+Ctx from a caller-supplied base Context
// into a parsed handler Context. The dispatch machinery owns Clauses /
// GlobalFlags / RemainingArgs; the base owns the runtime environment.
func inheritFromBase(target, base *Context) {
	if base == nil || target == nil {
		return
	}
	target.stdin = base.stdin
	target.stdout = base.stdout
	target.stderr = base.stderr
	target.ctx = base.ctx
	target.State = base.State
}

// Parse breaks arguments into clauses
func (cmd *Command) Parse(args []string) (*Context, error) {
	ctx := &Context{
		Command:        cmd,
		Clauses:        []Clause{},
		GlobalFlags:    make(map[string]interface{}),
		RawArgs:        args,
		deferredValues: make(map[string]*deferredValue),
	}

	currentClause := Clause{
		Separator:  "",
		Flags:      make(map[string]interface{}),
		Positional: []string{},
	}

	i := 0
	afterFlag := "" // the flag whose arguments args[i] directly follows
	for i < len(args) {
		arg := args[i]
		after := afterFlag
		afterFlag = ""

		// Check for -- (end of flag parsing)
		if arg == "--" {
			// Everything after -- goes to RemainingArgs
			if i+1 < len(args) {
				ctx.RemainingArgs = args[i+1:]
			}
			// Stop parsing
			break
		}

		// Check if this is a clause separator
		if cmd.isSeparator(arg) {
			// Save current clause
			ctx.Clauses = append(ctx.Clauses, currentClause)

			// Start new clause
			currentClause = Clause{
				Separator:  arg,
				Flags:      make(map[string]interface{}),
				Positional: []string{},
			}
			i++
			continue
		}

		// The flag form of a positional: the next element is taken
		// verbatim, whatever it looks like (see ArgFlag).
		if arg == ArgFlag {
			if i+1 >= len(args) {
				return nil, ParseError{Flag: arg, Message: "requires 1 argument(s)"}
			}
			currentClause.addPositional(args[i+1], "")
			i += 2
			continue
		}
		if arg == "+"+ArgFlag[1:] {
			return nil, ParseError{Flag: arg, Message: "has no + form; use " + ArgFlag}
		}

		// Check if this is a flag (starts with - or +)
		if strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "+") {
			consumed, err := cmd.parseFlag(args, i, &currentClause, ctx)
			if err != nil {
				return nil, err
			}
			afterFlag = flagTakes(arg, cmd.findFlagSpec("-"+strings.TrimLeft(arg, "+-")))
			i += consumed
			continue
		}

		// Positional argument
		currentClause.addPositional(arg, after)
		i++
	}

	// Save final clause
	ctx.Clauses = append(ctx.Clauses, currentClause)

	// Resolve deferred values now that all flags are parsed
	if err := cmd.resolveDeferredValues(ctx); err != nil {
		return nil, err
	}

	// Match positional arguments to positional flag specs
	if err := cmd.matchPositionals(ctx); err != nil {
		return nil, err
	}

	// Apply defaults
	cmd.applyDefaults(ctx)

	return ctx, nil
}

// looksLikeUnknownCommand: the first remaining argument is a bare word
// (not a flag), it names no subcommand, and the root has nowhere to put
// it — no handler, or a handler but no positional argument of its own
// while subcommands exist. `myapp frob` on a command whose root handler
// only prints a banner used to print the banner and exit 0 (ssql, found
// 2026-09-22 when a pipeline document with a misspelt command passed
// validation).
func (cmd *Command) looksLikeUnknownCommand(remaining []string) bool {
	if len(remaining) == 0 {
		return false
	}
	first := remaining[0]
	if strings.HasPrefix(first, "-") || strings.HasPrefix(first, "+") {
		return false
	}
	if cmd.handler == nil {
		return true
	}
	return len(cmd.subcommands) > 0 && len(cmd.positionalFlags()) == 0
}

// Check parses and validates args exactly as Execute would, running no
// handler and printing nothing: the same root-flag walk, subcommand
// resolution, clause parse and required-flag validation. It is the
// protocol surface for "is this argv a well-formed invocation of this
// command?" (ssql DFC134 §5.1: a pipeline runner validates every stage
// before it starts any), so consumers need not keep a second copy of the
// grammar. Help and meta flags (-help, -complete, -spec-json, …) are
// well-formed by definition. An unknown command is ErrUnknownCommand; an
// intermediate node with no handler is reported as one, since executing
// it would only print help.
func (cmd *Command) Check(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "-help", "--help", "-h", "-man", "-complete", "-help-at", "-completion-script", "-spec-json":
			return nil
		}
	}
	rootGlobalFlags, remaining, err := cmd.parseRootGlobalFlags(args)
	if err != nil {
		return err
	}
	if len(remaining) > 0 && cmd.hasSubcommand(remaining[0]) {
		path := []string{}
		currentSubcommands := cmd.subcommands
		var leaf *Subcommand
		argIndex := 0
		for argIndex < len(remaining) {
			subcmd := currentSubcommands[remaining[argIndex]]
			if subcmd == nil {
				break
			}
			path = append(path, remaining[argIndex])
			leaf = subcmd
			argIndex++
			if argIndex < len(remaining) {
				switch remaining[argIndex] {
				case "-help", "--help", "-h", "-man":
					return nil
				}
			}
			if subcmd.Subcommands == nil {
				break
			}
			currentSubcommands = subcmd.Subcommands
		}
		if leaf.Handler == nil {
			if len(leaf.Subcommands) > 0 {
				return fmt.Errorf("%q needs a subcommand", strings.Join(path, " "))
			}
			return fmt.Errorf("subcommand %q has no handler", strings.Join(path, " "))
		}
		ctx, err := cmd.parseSubcommand(leaf, rootGlobalFlags, remaining[argIndex:])
		if err != nil {
			return err
		}
		return cmd.validateSubcommand(leaf, ctx)
	}
	if cmd.looksLikeUnknownCommand(remaining) {
		return ErrUnknownCommand(remaining[0])
	}
	if cmd.handler == nil {
		return nil // bare `myapp` prints help
	}
	ctx, err := cmd.Parse(args)
	if err != nil {
		return err
	}
	return cmd.validate(ctx)
}

// parseFlag handles both -flag and +flag
func (cmd *Command) parseFlag(args []string, pos int, clause *Clause, ctx *Context) (int, error) {
	flagArg := args[pos]
	hasPlus := strings.HasPrefix(flagArg, "+")

	// Normalize to find flag spec (remove prefix)
	normalized := flagArg
	if hasPlus {
		normalized = "-" + flagArg[1:]
	}

	spec := cmd.findFlagSpec(normalized)
	if spec == nil {
		return 0, ParseError{
			Flag:    flagArg,
			Message: "unknown flag",
		}
	}

	// Determine target storage based on scope
	var target map[string]interface{}
	if spec.Scope == ScopeGlobal {
		target = ctx.GlobalFlags
	} else {
		target = clause.Flags
		clause.Order = append(clause.Order, spec.Names[0])
	}

	// Parse based on argument count
	if spec.ArgCount == 0 {
		// Boolean flag - no arguments
		value := true
		finalValue := cmd.getPrefixHandler()(spec.Names[0], hasPlus, value)
		target[spec.Names[0]] = finalValue
		return 1, nil
	}

	// Check we have enough arguments. A repeating last Arg asks the
	// command how many (FlagSpec.ArgRepeat); its refusal is the error.
	width, err := spec.argWidth(args, pos)
	if err != nil {
		return 0, ParseError{Flag: flagArg, Message: err.Error()}
	}
	if pos+width >= len(args) {
		msg := fmt.Sprintf("requires %d argument(s)", width)
		if spec.ArgRepeat != nil {
			msg = fmt.Sprintf("requires %d value(s) for %s, got %d", width-(spec.ArgCount-1), spec.ArgNames[spec.ArgCount-1], len(args)-pos-spec.ArgCount)
		}
		return 0, ParseError{Flag: flagArg, Message: msg}
	}

	// Parse arguments
	if spec.ArgCount == 1 && !hasPlus && spec.ArgRepeat == nil {
		// Check if we need deferred parsing
		needsDeferred := spec.ArgTypes[0] == ArgTime && spec.TimeZoneFromFlag != ""

		if needsDeferred {
			// Store for deferred parsing
			clauseIdx := len(ctx.Clauses) // Current clause index
			ctx.deferredValues[spec.Names[0]] = &deferredValue{
				rawString:   args[pos+1],
				spec:        spec,
				isGlobal:    spec.Scope == ScopeGlobal,
				clauseIndex: clauseIdx,
			}
			// Don't parse yet, just consume the argument
			return 1 + spec.ArgCount, nil
		}

		// Single argument - parse immediately
		value, err := parseArgValue(args[pos+1], spec.ArgTypes[0], spec, ctx.GlobalFlags)
		if err != nil {
			return 0, ParseError{
				Flag:    flagArg,
				Message: fmt.Sprintf("invalid argument: %v", err),
			}
		}

		// Apply prefix handler
		finalValue := cmd.getPrefixHandler()(spec.Names[0], hasPlus, value)

		// Handle slices (accumulate) vs single values (replace)
		if spec.IsSlice {
			existing, ok := target[spec.Names[0]]
			if !ok {
				target[spec.Names[0]] = []interface{}{finalValue}
			} else {
				slice := existing.([]interface{})
				target[spec.Names[0]] = append(slice, finalValue)
			}
		} else {
			target[spec.Names[0]] = finalValue
		}

		return 1 + spec.ArgCount, nil
	}

	// Multi-argument flag
	argMap := make(map[string]interface{})
	fixed := spec.ArgCount
	if spec.ArgRepeat != nil {
		fixed = spec.ArgCount - 1
	}
	for i := 0; i < fixed; i++ {
		value, err := parseArgValue(args[pos+1+i], spec.ArgTypes[i], spec, ctx.GlobalFlags)
		if err != nil {
			return 0, ParseError{
				Flag:    flagArg,
				Message: fmt.Sprintf("invalid argument %d: %v", i, err),
			}
		}
		argMap[spec.ArgNames[i]] = value
	}
	if spec.ArgRepeat != nil {
		// The repeating last Arg: width-fixed values, typed like the Arg.
		last := spec.ArgCount - 1
		values := make([]interface{}, 0, width-fixed)
		for i := fixed; i < width; i++ {
			value, err := parseArgValue(args[pos+1+i], spec.ArgTypes[last], spec, ctx.GlobalFlags)
			if err != nil {
				return 0, ParseError{
					Flag:    flagArg,
					Message: fmt.Sprintf("invalid argument %d: %v", i, err),
				}
			}
			values = append(values, value)
		}
		argMap[spec.ArgNames[last]] = values
	}

	// Apply prefix handler
	finalValue := cmd.getPrefixHandler()(spec.Names[0], hasPlus, argMap)

	// Handle slices (accumulate) vs single values (replace)
	if spec.IsSlice {
		existing, ok := target[spec.Names[0]]
		if !ok {
			target[spec.Names[0]] = []interface{}{finalValue}
		} else {
			slice := existing.([]interface{})
			target[spec.Names[0]] = append(slice, finalValue)
		}
	} else {
		target[spec.Names[0]] = finalValue
	}

	return 1 + width, nil
}

// parseArgValue converts a string to the appropriate type
func parseArgValue(value string, argType ArgType, spec *FlagSpec, globalFlags map[string]interface{}) (interface{}, error) {
	switch argType {
	case ArgString:
		return value, nil
	case ArgInt:
		return strconv.Atoi(value)
	case ArgFloat:
		return strconv.ParseFloat(value, 64)
	case ArgBool:
		return strconv.ParseBool(value)
	case ArgDuration:
		return time.ParseDuration(value)
	case ArgTime:
		return parseTimeValue(value, spec, globalFlags)
	default:
		return value, nil
	}
}

// parseTimeValue parses a time string using the spec's time configuration
func parseTimeValue(value string, spec *FlagSpec, globalFlags map[string]interface{}) (time.Time, error) {
	formats := spec.TimeFormats
	if len(formats) == 0 {
		formats = []string{time.RFC3339} // Default format
	}

	// Determine timezone
	timezone := spec.TimeZone

	// Try to resolve timezone from TimeZoneFromFlag
	if spec.TimeZoneFromFlag != "" {
		// Look up the timezone from globalFlags
		if tzValue, ok := globalFlags[spec.TimeZoneFromFlag]; ok {
			if tzStr, ok := tzValue.(string); ok {
				timezone = tzStr
			}
		}
	}

	if timezone == "" {
		timezone = "Local"
	}

	// Load location
	var loc *time.Location
	if timezone == "Local" {
		loc = time.Local
	} else {
		var err error
		loc, err = time.LoadLocation(timezone)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid timezone %q: %w", timezone, err)
		}
	}

	// Try each format
	var lastErr error
	for _, format := range formats {
		t, err := time.ParseInLocation(format, value, loc)
		if err == nil {
			return t, nil // Success!
		}
		lastErr = err
	}

	return time.Time{}, fmt.Errorf("could not parse %q with any format: %w", value, lastErr)
}

// resolveDeferredValues parses values that were deferred because they depend on other flags
func (cmd *Command) resolveDeferredValues(ctx *Context) error {
	for flagName, deferred := range ctx.deferredValues {
		// Now that all flags are parsed, we can resolve dependencies
		value, err := parseArgValue(deferred.rawString, deferred.spec.ArgTypes[0],
			deferred.spec, ctx.GlobalFlags)
		if err != nil {
			return ParseError{
				Flag:    flagName,
				Message: fmt.Sprintf("deferred parsing failed: %v", err),
			}
		}

		// Store in correct location
		if deferred.isGlobal {
			ctx.GlobalFlags[flagName] = value
		} else {
			// For local flags, store in the appropriate clause
			if deferred.clauseIndex < len(ctx.Clauses) {
				ctx.Clauses[deferred.clauseIndex].Flags[flagName] = value
			}
		}
	}
	return nil
}

// applyDefaults applies default values to flags that weren't specified
func (cmd *Command) applyDefaults(ctx *Context) {
	for _, spec := range cmd.flags {
		if spec.Default == nil {
			continue
		}

		if spec.Scope == ScopeGlobal {
			if _, exists := ctx.GlobalFlags[spec.Names[0]]; !exists {
				ctx.GlobalFlags[spec.Names[0]] = spec.Default
			}
		} else {
			// Apply to each clause
			for i := range ctx.Clauses {
				if _, exists := ctx.Clauses[i].Flags[spec.Names[0]]; !exists {
					ctx.Clauses[i].Flags[spec.Names[0]] = spec.Default
				}
			}
		}
	}
}

// validate checks required flags and runs custom validators
func (cmd *Command) validate(ctx *Context) error {
	for _, spec := range cmd.flags {
		if spec.Required {
			if spec.Scope == ScopeGlobal {
				if _, exists := ctx.GlobalFlags[spec.Names[0]]; !exists {
					return ValidationError{
						Flag:    spec.Names[0],
						Message: "required flag not provided",
					}
				}
			} else {
				// For local flags, check at least one clause has it
				found := false
				for _, clause := range ctx.Clauses {
					if _, exists := clause.Flags[spec.Names[0]]; exists {
						found = true
						break
					}
				}
				if !found {
					return ValidationError{
						Flag:    spec.Names[0],
						Message: "required flag not provided in any clause",
					}
				}
			}
		}

		// Run custom validator if provided
		if spec.Validator != nil {
			if spec.Scope == ScopeGlobal {
				if value, exists := ctx.GlobalFlags[spec.Names[0]]; exists {
					if err := spec.Validator(value); err != nil {
						return ValidationError{
							Flag:    spec.Names[0],
							Message: err.Error(),
						}
					}
				}
			} else {
				// Validate in each clause
				for i, clause := range ctx.Clauses {
					if value, exists := clause.Flags[spec.Names[0]]; exists {
						if err := spec.Validator(value); err != nil {
							return ValidationError{
								Flag:    fmt.Sprintf("%s (clause %d)", spec.Names[0], i),
								Message: err.Error(),
							}
						}
					}
				}
			}
		}
	}

	return nil
}

// matchPositionals matches positional arguments to positional flag specs
func (cmd *Command) matchPositionals(ctx *Context) error {
	positionalSpecs := cmd.positionalFlags()
	// A command that dispatches to subcommands sees the subcommand name
	// and its arguments as positionals here; strictness applies in the
	// leaf (parseSubcommand's tempCmd), not at the dispatcher.
	strict := cmd.strictPositionals && len(cmd.subcommands) == 0
	if len(positionalSpecs) == 0 {
		// No positional specs defined: nothing to match, and under
		// StrictPositionals nothing may be given.
		for _, c := range ctx.Clauses {
			if strict && len(c.Positional) > 0 {
				return cmd.unexpectedPositional(c.Positional[0], c.positionalAfter(0))
			}
		}
		return nil
	}

	// Separate global and local positionals
	var globalPositionals []*FlagSpec
	var localPositionals []*FlagSpec
	for _, spec := range positionalSpecs {
		if spec.Scope == ScopeGlobal {
			globalPositionals = append(globalPositionals, spec)
		} else {
			localPositionals = append(localPositionals, spec)
		}
	}

	// Match global positionals once (from first clause's positional args)
	if len(globalPositionals) > 0 && len(ctx.Clauses) > 0 {
		// Collect all positional args from the first clause
		positionalArgs := ctx.Clauses[0].Positional
		consumed, err := cmd.matchPositionalsToSpecs(globalPositionals, positionalArgs, ctx.GlobalFlags)
		if err != nil {
			return err
		}
		// Remove consumed args from first clause
		c := &ctx.Clauses[0]
		c.Positional = positionalArgs[consumed:]
		if consumed < len(c.after) {
			c.after = c.after[consumed:]
		} else {
			c.after = nil
		}
	}

	// Match local positionals in each clause
	for i := range ctx.Clauses {
		positionalArgs := ctx.Clauses[i].Positional
		consumed := 0
		if len(localPositionals) > 0 {
			var err error
			consumed, err = cmd.matchPositionalsToSpecs(localPositionals, positionalArgs, ctx.Clauses[i].Flags)
			if err != nil {
				return fmt.Errorf("clause %d: %w", i, err)
			}
			// Note: we keep remaining positional args in clause for backward compatibility
		}
		if strict && consumed < len(positionalArgs) {
			return cmd.unexpectedPositional(positionalArgs[consumed], ctx.Clauses[i].positionalAfter(consumed))
		}
	}

	return nil
}

// unexpectedPositional is the StrictPositionals error for an argument no
// positional spec consumed. after is what the argument came straight
// after when that was a flag ("-rank takes 1 argument (result)"): the
// likeliest mistake is that flag given one argument too many, so the
// error leads with it.
func (cmd *Command) unexpectedPositional(arg, after string) error {
	name := cmd.name
	if name == "" {
		name = "this command"
	}
	lead := ""
	if after != "" {
		lead = fmt.Sprintf("%s, so %q is left over; ", after, arg)
	}
	if len(cmd.positionalFlags()) == 0 {
		return fmt.Errorf("unexpected argument %q: %s%s takes no positional arguments (see -help)", arg, lead, name)
	}
	return fmt.Errorf("unexpected argument %q: %s%s takes no further positional arguments (see -help)", arg, lead, name)
}

// flagTakes says what flag (as written) takes: "-rank takes 1 argument
// (result)", "-desc takes no arguments". "" for a flag whose count its
// earlier arguments decide (Repeat), where "too many" has no one answer.
func flagTakes(written string, spec *FlagSpec) string {
	switch {
	case spec == nil || spec.ArgRepeat != nil:
		return ""
	case spec.ArgCount == 0:
		return written + " takes no arguments"
	case spec.ArgCount == 1:
		return fmt.Sprintf("%s takes 1 argument (%s)", written, strings.Join(spec.ArgNames, " "))
	}
	return fmt.Sprintf("%s takes %d arguments (%s)", written, spec.ArgCount, strings.Join(spec.ArgNames, " "))
}

// matchPositionalsToSpecs matches positional arguments to specs and stores in target map
func (cmd *Command) matchPositionalsToSpecs(specs []*FlagSpec, args []string, target map[string]interface{}) (int, error) {
	argIndex := 0

	for _, spec := range specs {
		if spec.IsVariadic {
			// Variadic consumes all remaining args
			if argIndex < len(args) {
				remaining := args[argIndex:]
				values := make([]interface{}, len(remaining))
				for i, arg := range remaining {
					val, err := parseArgValue(arg, spec.ArgTypes[0], spec, nil)
					if err != nil {
						return argIndex, ParseError{
							Flag:    spec.Names[0],
							Message: fmt.Sprintf("invalid value %q: %v", arg, err),
						}
					}
					values[i] = val
				}
				target[spec.Names[0]] = values
				argIndex = len(args) // Consumed all
			}
			// If no args left, variadic gets empty slice (handled by defaults)
			break
		}

		// Non-variadic: consume one arg
		if argIndex < len(args) {
			val, err := parseArgValue(args[argIndex], spec.ArgTypes[0], spec, nil)
			if err != nil {
				return argIndex, ParseError{
					Flag:    spec.Names[0],
					Message: fmt.Sprintf("invalid value %q: %v", args[argIndex], err),
				}
			}
			target[spec.Names[0]] = val
			argIndex++
		}
		// If no arg available, leave unset (will use default or fail validation if required)
	}

	return argIndex, nil
}

// parseRootGlobalFlags parses only the root global flags and returns remaining args
func (cmd *Command) parseRootGlobalFlags(args []string) (map[string]interface{}, []string, error) {
	flags := make(map[string]interface{})
	i := 0

	for i < len(args) {
		arg := args[i]

		// Stop at first non-flag
		if !strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "+") {
			break
		}

		// Find if this is a root global flag
		spec := cmd.findRootGlobalFlag(arg)
		if spec == nil {
			// Not a root global flag - stop here
			break
		}

		// Parse flag value
		if spec.ArgCount == 0 {
			// Boolean flag
			flags[spec.Names[0]] = true
			i++
		} else {
			// Flag with arguments
			width, err := spec.argWidth(args, i)
			if err != nil {
				return nil, nil, fmt.Errorf("flag %s: %v", spec.Names[0], err)
			}
			if i+width >= len(args) {
				return nil, nil, fmt.Errorf("flag %s requires %d argument(s)", spec.Names[0], width)
			}

			// Parse the arguments
			if spec.ArgCount == 1 && spec.ArgRepeat == nil {
				// Single argument
				value, err := parseArgValue(args[i+1], spec.ArgTypes[0], spec, flags)
				if err != nil {
					return nil, nil, fmt.Errorf("flag %s: %v", spec.Names[0], err)
				}
				flags[spec.Names[0]] = value
			} else {
				// Multi-argument flag
				argMap := make(map[string]interface{})
				fixed := spec.ArgCount
				if spec.ArgRepeat != nil {
					fixed = spec.ArgCount - 1
				}
				for j := 0; j < fixed; j++ {
					value, err := parseArgValue(args[i+1+j], spec.ArgTypes[j], spec, flags)
					if err != nil {
						return nil, nil, fmt.Errorf("flag %s argument %d: %v", spec.Names[0], j, err)
					}
					argMap[spec.ArgNames[j]] = value
				}
				if spec.ArgRepeat != nil {
					last := spec.ArgCount - 1
					values := make([]interface{}, 0, width-fixed)
					for j := fixed; j < width; j++ {
						value, err := parseArgValue(args[i+1+j], spec.ArgTypes[last], spec, flags)
						if err != nil {
							return nil, nil, fmt.Errorf("flag %s argument %d: %v", spec.Names[0], j, err)
						}
						values = append(values, value)
					}
					argMap[spec.ArgNames[last]] = values
				}
				flags[spec.Names[0]] = argMap
			}

			i += 1 + width
		}
	}

	return flags, args[i:], nil
}

// findRootGlobalFlag finds a root global flag by name
func (cmd *Command) findRootGlobalFlag(name string) *FlagSpec {
	for _, spec := range cmd.flags {
		if spec.Scope == ScopeGlobal {
			for _, n := range spec.Names {
				if n == name {
					return spec
				}
			}
		}
	}
	return nil
}

// parseSubcommand parses a subcommand with its flags and clauses
func (cmd *Command) parseSubcommand(subcmd *Subcommand, rootGlobals map[string]interface{}, args []string) (*Context, error) {
	// Create a temporary command with both root global flags and subcommand's flags
	// This allows root globals to be specified after the subcommand name
	tempCmd := &Command{
		name:              subcmd.Name,
		flags:             append(cmd.rootGlobalFlags(), subcmd.Flags...),
		separators:        subcmd.Separators,
		prefixHandler:     cmd.prefixHandler,
		strictPositionals: cmd.strictPositionals,
	}

	// Parse using standard parser
	ctx, err := tempCmd.Parse(args)
	if err != nil {
		return nil, err
	}

	// Merge root globals into context
	for k, v := range rootGlobals {
		ctx.GlobalFlags[k] = v
	}

	// Set the actual command reference
	ctx.Command = cmd

	return ctx, nil
}

// validateSubcommand validates a parsed subcommand context
func (cmd *Command) validateSubcommand(subcmd *Subcommand, ctx *Context) error {
	// Create temporary command for validation
	tempCmd := &Command{
		flags: subcmd.Flags,
	}

	return tempCmd.validate(ctx)
}

// helpParent is the name a subcommand's help is headed under: the program
// and every subcommand on path before the last, so `prog to table` is
// headed "prog to table", not "prog table". -help, -man and HelpAt share it.
func helpParent(prog string, path []string) string {
	if len(path) <= 1 {
		return prog
	}
	return prog + " " + strings.Join(path[:len(path)-1], " ")
}
