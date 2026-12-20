package completionflags

import (
	"slices"
	"strings"
	"testing"
)

// TestWithoutFlag: a flag is removed where the parser would read it as
// that flag, and only there. A word spelled like it that is the argument of
// another flag, an -arg VALUE, or after -- stays (ssql recorded
// `where -if name eq -generate` as `where -if name eq`, 2026-12-19).
func TestWithoutFlag(t *testing.T) {
	cmd := NewCommand("tool").Description("t").
		Flag("-verbose").Bool().Global().Help("v").Done().
		Subcommand("where").Description("filter").Separators("+").
		Flag("-if").Args(3).Local().Accumulate().Help("cond").Done().
		Flag("-generate", "-g").Bool().Global().Help("gen").Done().
		Flag("FIELDS").String().Variadic().Help("f").Done().
		Handler(func(*Context) error { return nil }).Done().
		Subcommand("from").Description("source").
		Subcommand("csv").Description("csv").
		Flag("FILE").String().Help("file").Done().
		Flag("-columns").String().Accumulate().Help("cols").Done().
		Flag("-generate", "-g").Bool().Global().Help("gen").Done().
		Handler(func(*Context) error { return nil }).Done().
		Done().
		Build()

	cases := []struct {
		args, want string
		name       string
		found      bool
	}{
		{"where -if name eq -generate", "where -if name eq -generate", "-generate", false},
		{"where -if name eq x -generate", "where -if name eq x", "-generate", true},
		{"where -g -if a eq -g", "where -if a eq -g", "-generate", true},
		{"where -if a eq b + -if c eq d -g", "where -if a eq b + -if c eq d", "-generate", true},
		{"where +if a eq -g -g", "where +if a eq -g", "-generate", true},
		{"where -arg -generate", "where -arg -generate", "-generate", false},
		{"where -- -generate", "where -- -generate", "-generate", false},
		{"where -bogus -generate", "where -bogus", "-generate", true},
		{"where -if a eq", "where -if a eq", "-generate", false},
		{"from csv f.csv -columns -g -generate", "from csv f.csv -columns -g", "-g", true},
		{"from csv -generate f.csv", "from csv f.csv", "-generate", true},
		{"-verbose where -verbose x", "where x", "-verbose", true},
		{"where -if a eq -verbose", "where -if a eq -verbose", "-verbose", false},
		{"where -generate", "where -generate", "-nope", false},
	}
	for _, c := range cases {
		got, found := cmd.WithoutFlag(strings.Fields(c.args), c.name)
		if !slices.Equal(got, strings.Fields(c.want)) || found != c.found {
			t.Errorf("WithoutFlag(%q, %s) = %q, %v; want %q, %v", c.args, c.name, strings.Join(got, " "), found, c.want, c.found)
		}
	}
}
