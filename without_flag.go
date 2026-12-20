package completionflags

import "strings"

// WithoutFlag returns args, given as Execute takes them (root flags, the
// subcommand path, then the subcommand's arguments), without each
// occurrence of the flag called name and the arguments it takes. found
// reports whether any occurrence was removed.
//
// The words are read the way the parser reads them, so a word spelled like
// the flag that is really something else stays: the argument of another
// flag (`-if name eq -generate`), the VALUE of an -arg, and everything
// after --. Any of the flag's names matches, with either prefix. A program
// that records its own command line without a mode flag uses this instead
// of dropping every word equal to the flag's name, which also dropped a
// value that happened to be spelled that way.
//
// It runs nothing and reports no errors: an unknown flag counts as one
// word, and a flag whose arguments run past the end takes what is left,
// so args the parser would refuse are still walked as far as they go.
func (cmd *Command) WithoutFlag(args []string, name string) (rest []string, found bool) {
	rest = make([]string, 0, len(args))
	i := 0

	// Root flags before the subcommand path, as parseRootGlobalFlags reads
	// them.
	for i < len(args) && (strings.HasPrefix(args[i], "-") || strings.HasPrefix(args[i], "+")) {
		spec := cmd.findRootGlobalFlag(args[i])
		if spec == nil {
			break
		}
		n := spanWords(spec, args, i)
		if spec.hasName(name) {
			found = true
		} else {
			rest = append(rest, args[i:i+n]...)
		}
		i += n
	}

	// The subcommand path, as ExecuteWith walks it; the leaf parses the rest
	// with the root's global flags beside its own (parseSubcommand).
	leaf := cmd
	subs := cmd.subcommands
	for i < len(args) && subs != nil {
		sub := subs[args[i]]
		if sub == nil {
			break
		}
		rest = append(rest, args[i])
		i++
		leaf = &Command{
			name:          sub.Name,
			flags:         append(cmd.rootGlobalFlags(), sub.Flags...),
			separators:    sub.Separators,
			prefixHandler: cmd.prefixHandler,
		}
		subs = sub.Subcommands
	}

	// The arguments, as Parse walks them.
	for i < len(args) {
		arg := args[i]
		switch {
		case arg == "--":
			return append(rest, args[i:]...), found
		case leaf.isSeparator(arg):
			rest = append(rest, arg)
			i++
		case arg == ArgFlag:
			n := min(2, len(args)-i)
			rest = append(rest, args[i:i+n]...)
			i += n
		case strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "+"):
			spec := leaf.findFlagSpec("-" + arg[1:])
			if spec == nil {
				rest = append(rest, arg)
				i++
				continue
			}
			n := spanWords(spec, args, i)
			if spec.hasName(name) {
				found = true
			} else {
				rest = append(rest, args[i:i+n]...)
			}
			i += n
		default:
			rest = append(rest, arg)
			i++
		}
	}
	return rest, found
}

// spanWords is how many words the flag at args[pos] covers with its
// arguments, cut at the end of args.
func spanWords(spec *FlagSpec, args []string, pos int) int {
	return min(1+spec.argWidthOrCount(args, pos), len(args)-pos)
}

// hasName reports whether name, with either prefix, is one of the spec's
// names.
func (spec *FlagSpec) hasName(name string) bool {
	if strings.HasPrefix(name, "+") {
		name = "-" + name[1:]
	}
	for _, n := range spec.Names {
		if n == name {
			return true
		}
	}
	return false
}
