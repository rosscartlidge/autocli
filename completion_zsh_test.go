package completionflags

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// zshDemoEnv makes the test binary act as the demo program below, so the
// zsh tests drive a real autocli program without building one.
const zshDemoEnv = "AUTOCLI_ZSH_TEST_PROG"

func init() {
	if os.Getenv(zshDemoEnv) != "1" {
		return
	}
	if err := zshDemoCommand().Execute(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// zshDemoCommand is a small program: a -color flag with fixed values, a
// -pipes flag whose one candidate counts the pipes in the line the shell
// passed (so a test can see AUTOCLI_LINE arrive), a -seen flag saying
// whether a <(…) reached the program as the placeholder, and a FILE
// positional.
func zshDemoCommand() *Command {
	return NewCommand("demo").
		Flag("-color").
			String().
			Completer(&StaticCompleter{Options: []string{"red", "green"}}).
			Help("A colour").
			Done().

		Flag("-pipes").
			String().
			Completer(CompletionFunc(func(ctx CompletionContext) ([]string, error) {
				return []string{fmt.Sprintf("pipes%d", strings.Count(ctx.Line, "|"))}, nil
			})).
			Help("Counts the pipes in AUTOCLI_LINE").
			Done().

		Flag("-seen").
			String().
			Completer(CompletionFunc(func(ctx CompletionContext) ([]string, error) {
				for _, a := range ctx.Args {
					if a == "/dev/fd/63" {
						return []string{"procsub"}, nil
					}
				}
				return []string{"raw"}, nil
			})).
			Help("Says whether a <(…) arrived as the placeholder").
			Done().

		Flag("FILE").
			String().
			Completer(&FileCompleter{}).
			Help("A file").
			Done().

		Handler(func(ctx *Context) error { return nil }).
		Build()
}

func zshScript(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	if err := zshDemoCommand().ExecuteWith([]string{"-completion-script", "zsh"}, (&Context{}).SetStdout(&out)); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// TestZshCompletionScriptParses checks the generated script with zsh -n.
func TestZshCompletionScriptParses(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}
	f := filepath.Join(t.TempDir(), "c.zsh")
	if err := os.WriteFile(f, []byte(zshScript(t)), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(zsh, "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("zsh -n: %v\n%s", err, out)
	}
	// The body inside the here-document must parse too.
	body := zshScript(t)
	body = body[strings.Index(body, "<<'__AUTOCLI_ZSH_END__'\n")+len("<<'__AUTOCLI_ZSH_END__'\n"):]
	body = body[:strings.Index(body, "\n__AUTOCLI_ZSH_END__")]
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(zsh, "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("zsh -n on the body: %v\n%s", err, out)
	}
}

// TestZshCompletionScriptRefusesBash: evaluated in bash it says which
// script to use and defines nothing.
func TestZshCompletionScriptRefusesBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	c := exec.Command(bash, "--norc", "-c", `eval "$1"; declare -F _autocli_zsh_complete && echo DEFINED; true`, "x", zshScript(t))
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	got := string(out)
	if !strings.Contains(got, "this completion script is for zsh; in bash use") || strings.Contains(got, "DEFINED") {
		t.Fatalf("bash did not refuse the zsh script:\n%s", got)
	}
}

// TestCompletionScriptUnknownShell fails loudly.
func TestCompletionScriptUnknownShell(t *testing.T) {
	err := zshDemoCommand().ExecuteWith([]string{"-completion-script", "fish"}, (&Context{}).SetStdout(&bytes.Buffer{}))
	if err == nil || !strings.Contains(err.Error(), `unknown shell "fish"`) {
		t.Fatalf("got %v", err)
	}
}

// TestCompletionLineFromEnv: -complete hands AUTOCLI_LINE to completers
// as CompletionContext.Line; without it Line is empty.
func TestCompletionLineFromEnv(t *testing.T) {
	run := func() string {
		var out bytes.Buffer
		if err := zshDemoCommand().ExecuteWith([]string{"-complete", "2", "-pipes", ""}, (&Context{}).SetStdout(&out)); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}
	t.Setenv(LineEnv, "a | b | demo -pipes ")
	if got := run(); got != "pipes2" {
		t.Errorf("with %s: got %q, want pipes2", LineEnv, got)
	}
	t.Setenv(LineEnv, "")
	if got := run(); got != "pipes0" {
		t.Errorf("without %s: got %q, want pipes0", LineEnv, got)
	}
	got, err := zshDemoCommand().CompleteWithContext([]string{"-pipes", ""}, 2, CompletionContext{Line: "x | y | z | demo -pipes "})
	if err != nil || len(got) != 1 || got[0] != "pipes3" {
		t.Errorf("CompleteWithContext seed Line: got %v, %v", got, err)
	}
}

// zshPtyDriver drives an interactive zsh in a real pty: it types each
// case's text, presses Tab, and reports the line zsh redraws.
const zshPtyDriver = `
import os, pty, re, select, sys, time
zdot, case_text = sys.argv[1], sys.argv[2]

def read_for(fd, secs):
    buf = b""
    end = time.time() + secs
    while time.time() < end:
        r, _, _ = select.select([fd], [], [], 0.1)
        if r:
            try:
                d = os.read(fd, 65536)
            except OSError:
                break
            if not d:
                break
            buf += d
    return buf.decode("utf-8", "replace")

pid, fd = pty.fork()
if pid == 0:
    os.environ["ZDOTDIR"] = zdot
    os.execvp("zsh", ["zsh", "-d", "-i"])   # -d: no /etc rc files (Debian's runs compinit)
def read_until(fd, want, secs):
    buf = ""
    end = time.time() + secs
    while time.time() < end and want not in buf:
        buf += read_for(fd, 0.1)
    return buf

out = read_until(fd, "% ", 5.0)
os.write(fd, case_text.encode() + b"\t")
out += read_for(fd, 1.0)
os.write(fd, b"\x15")          # kill the line
os.write(fd, b"exit\r")
read_for(fd, 0.5)
out = re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", out)   # colours, cursor moves
out = re.sub(r".\x08", "", out)                    # an echo zsh backs over
sys.stdout.write(out)
`

// TestZshCompletionPTY is the real test: an interactive zsh with the
// script evaluated after compinit, and before it, completes a flag's
// values, inside a <(…), and sees the pipeline through AUTOCLI_LINE;
// with no compinit at all it starts one that does not stop to ask.
func TestZshCompletionPTY(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "demo")); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(dir, "driver.py")
	if err := os.WriteFile(driver, []byte(zshPtyDriver), 0o644); err != nil {
		t.Fatal(err)
	}

	orders := map[string]string{
		// No compinit at all (a stock ~/.zshrc): the script starts it.
		"no-compinit": "eval \"$(demo -completion-script zsh)\"\n",
		// …even with an insecure directory in $fpath, where a plain
		// compinit would stop and ask.
		"no-compinit-insecure-fpath": "mkdir -p $ZDOTDIR/insecure && chmod 777 $ZDOTDIR/insecure\nfpath=($ZDOTDIR/insecure $fpath)\neval \"$(demo -completion-script zsh)\"\n",
		"compinit-first": "autoload -Uz compinit && compinit -u -D\neval \"$(demo -completion-script zsh)\"\n",
		"compinit-after": "eval \"$(demo -completion-script zsh)\"\nautoload -Uz compinit && compinit -u -D\n",
	}
	cases := []struct{ name, text, want string }{
		{"flag-value", "demo -color gr", "demo -color green "},
		{"line-reaches-completer", "echo a | echo b | demo -pipes ", "demo -pipes pipes2 "},
		{"inside-procsub", "cat <(demo -color r", "<(demo -color red "},
		{"after-procsub", "demo <(echo x) -color gr", "-color green "},
		{"procsub-collapsed", "demo <(echo x y) -seen ", "-seen procsub "},
	}
	for order, rc := range orders {
		zdot := filepath.Join(dir, order)
		if err := os.MkdirAll(zdot, 0o755); err != nil {
			t.Fatal(err)
		}
		zshrc := "PS1='%% '\nPATH=" + bin + ":$PATH\nexport " + zshDemoEnv + "=1\n" + rc
		if err := os.WriteFile(filepath.Join(zdot, ".zshrc"), []byte(zshrc), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			t.Run(order+"/"+c.name, func(t *testing.T) {
				out, err := exec.Command(py, driver, zdot, c.text).CombinedOutput()
				if err != nil {
					t.Fatalf("driver: %v\n%s", err, out)
				}
				if !strings.Contains(string(out), c.want) {
					t.Fatalf("Tab after %q: want %q on the line, got:\n%q", c.text, c.want, out)
				}
			})
		}
	}
}
