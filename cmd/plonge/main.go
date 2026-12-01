// Command plonge finds the caches that developer tools leave on disk.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/mattt/plonge/internal/disk"
	"github.com/mattt/plonge/internal/engine"
	"github.com/mattt/plonge/internal/global"
	"github.com/mattt/plonge/internal/mcpserver"
	"github.com/mattt/plonge/internal/mise"
	"github.com/mattt/plonge/internal/report"
	"github.com/mattt/plonge/internal/scan"
)

const usage = `Usage: plonge <command> [options]

Plonge finds the caches that developer tools and coding agents leave on disk.

Commands:
  scan      Report project caches; delete nothing
  clean     Delete caches in quiet projects (a dry run unless --apply)
  protect   Keep every project cache in a Git checkout
  unprotect Remove the protection that protect added
  disk      Print the free space on your home directory's volume
  mcp       Serve scan, clean, and disk to coding agents over stdio
  version   Print the version of Plonge (also --version)

Run "plonge <command> --help" for the options of a command.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "-version", "--version", "version":
		return runVersion(args[1:], stdout, stderr)
	case "scan":
		return runScan(args[1:], stdout, stderr)
	case "clean":
		return runClean(args[1:], stdout, stderr)
	case "protect":
		return runProtect(args[1:], stdout, stderr)
	case "unprotect":
		return runUnprotect(args[1:], stdout, stderr)
	case "disk":
		return runDisk(args[1:], stdout, stderr)
	case "mcp":
		return runMCP(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "plonge: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

const scanUsage = `Usage: plonge scan [--root <dir>]... [--no-mise] [--global] [--json]

Scan reports caches in projects recorded by mise and in each --root directory.
A root is a directory to scan; it must be in a Git work tree.
A root outside one is skipped, but the roots inside it are still scanned.
Scan refuses a cache that is or holds a Git repository,
other than the unchanged dependency clones that SwiftPM can restore,
or that holds an entry that its rule's refuse_inside paths protect, and lists it.
It keeps the caches in a checkout that plonge protect marked or that a
protect pattern in the rules file matches, and lists each such checkout.
Scan deletes nothing. With --global, it also reports global caches.

Options:
`

// rootList collects repeated --root flags.
type rootList []string

func (r *rootList) String() string { return strings.Join(*r, ",") }

func (r *rootList) Set(v string) error {
	if v == "" {
		return errors.New("empty root")
	}
	abs, err := filepath.Abs(v)
	if err != nil {
		return err
	}
	*r = append(*r, abs)
	return nil
}

type scanOptions struct {
	roots  rootList
	noMise bool
	json   bool
}

func (o *scanOptions) bind(fs *flag.FlagSet) {
	fs.Var(&o.roots, "root", "add a project `dir` to scan (repeatable)")
	fs.BoolVar(&o.noMise, "no-mise", false, "scan only the --root directories")
	fs.BoolVar(&o.json, "json", false, "print the report as JSON")
}

func (o *scanOptions) selection() engine.Selection {
	return engine.Selection{Roots: o.roots, NoMise: o.noMise}
}

// parse parses args with fs and reports whether the command should go on.
// When it should not, code is the exit code.
func parse(fs *flag.FlagSet, usage string, args []string, stdout, stderr io.Writer) (code int, ok bool) {
	var parseOut strings.Builder
	fs.SetOutput(&parseOut)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fs.SetOutput(stdout)
			fs.Usage()
			return 0, false
		}
		fmt.Fprint(stderr, parseOut.String())
		return 2, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "plonge %s: unexpected argument %q\n", fs.Name(), fs.Arg(0))
		return 2, false
	}
	return 0, true
}

// parseDir parses args with fs as parse does, and also takes
// one directory argument before or after the options.
// The directory is "." when args have none.
func parseDir(fs *flag.FlagSet, usage string, args []string, stdout, stderr io.Writer) (dir string, code int, ok bool) {
	var parseOut strings.Builder
	fs.SetOutput(&parseOut)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}
	dir = "."
	for i := 0; ; i++ {
		if err := fs.Parse(args); err != nil {
			if err == flag.ErrHelp {
				fs.SetOutput(stdout)
				fs.Usage()
				return "", 0, false
			}
			fmt.Fprint(stderr, parseOut.String())
			return "", 2, false
		}
		if fs.NArg() == 0 {
			return dir, 0, true
		}
		if i > 0 {
			fmt.Fprintf(stderr, "plonge %s: unexpected argument %q\n", fs.Name(), fs.Arg(0))
			return "", 2, false
		}
		if dir = fs.Arg(0); dir == "" {
			fmt.Fprintf(stderr, "plonge %s: empty directory\n", fs.Name())
			return "", 2, false
		}
		args = fs.Args()[1:]
	}
}

func checkRoots(name string, o scanOptions, stderr io.Writer) bool {
	if o.noMise && len(o.roots) == 0 {
		fmt.Fprintf(stderr, "plonge %s: --no-mise needs at least one --root\n", name)
		return false
	}
	return true
}

func runScan(args []string, stdout, stderr io.Writer) int {
	var opts scanOptions
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	opts.bind(fs)
	withGlobal := fs.Bool("global", false, "also report caches outside projects")
	if code, ok := parse(fs, scanUsage, args, stdout, stderr); !ok {
		return code
	}
	if !checkRoots("scan", opts, stderr) {
		return 2
	}
	sel := opts.selection()
	sel.Global = *withGlobal
	inv, err := engine.Inspect(context.Background(), sel)
	if err != nil {
		fmt.Fprintf(stderr, "plonge scan: %v\n", err)
		return 1
	}
	rep := inv.Report
	if opts.json {
		err = report.WriteJSON(stdout, rep)
	} else {
		for _, e := range rep.Errors {
			fmt.Fprintf(stderr, "plonge scan: %s\n", e)
		}
		err = report.WriteTable(stdout, rep, inv.Env.Home)
	}
	if err != nil {
		fmt.Fprintf(stderr, "plonge scan: %v\n", err)
		return 1
	}
	return 0
}

const cleanUsage = `Usage: plonge clean [--apply] [--include-active] [--min-size <size>]
                    [--root <dir>]... [--no-mise] [--json]
       plonge clean --global [--apply] [--include-clear] [--json]

Clean selects project caches as scan does, and lists the roots that it skipped.
Without --apply, it deletes nothing.
With --apply, it deletes selected directories that Git ignores, that contain
no tracked files, and that are not and do not hold a Git repository,
other than the unchanged dependency clones that SwiftPM can restore.
A quiet project has known activity at least quiet_hours old
(default: 24 hours). Active projects have newer or unknown activity.
Use --include-active to select them too. Projects that Paseo reports as busy
(with a running or initializing agent) are excluded. If paseo is on PATH but
its status cannot be read, every project is busy and nothing is deleted;
fix Paseo, or remove paseo from PATH for that run.
Clean keeps every cache in a protected checkout; no option overrides that.
Run plonge unprotect <dir> to remove a mark.

With --global, clean works only on caches outside projects:
it lists each rule's cleanup action, and with --apply it runs eligible actions.
Global cleanup does not check project activity. A clear rule requires
--include-clear because it can remove cached data still in use.
A size marked (whole cache) is the size of a prune rule's cache;
the tool's policy removes only part of it.

With --apply, clean estimates the space freed from the sizes of the caches,
and reports the change in free space on your home directory's volume,
which other processes and snapshots can also change.
On macOS, a size counts each file's private size from APFS, which leaves out
blocks shared with clones or kept by snapshots, and adds back, once, the
blocks of full clones that are all in the cache, even if a snapshot keeps
them. Compressed files, and volumes without private sizes, use allocated
blocks. So a size can be smaller or larger than the space that cleanup frees.
A rule with delete_contents deletes what is in its path, after checks
that the path is not the home directory, a symlink, or in a Git repository,
that it holds no Git repository at any depth,
and that it holds no entry named in the rule's refuse_names.
It leaves the entries named in the rule's keep_names, and does not check them.

Options:
`

func runClean(args []string, stdout, stderr io.Writer) int {
	var opts scanOptions
	fs := flag.NewFlagSet("clean", flag.ContinueOnError)
	opts.bind(fs)
	apply := fs.Bool("apply", false, "delete selected caches; without it, show a dry run")
	includeActive := fs.Bool("include-active", false, "also select active projects; exclude busy projects")
	minSize := fs.String("min-size", "", "skip caches smaller than `size`, such as 100MiB")
	withGlobal := fs.Bool("global", false, "select global cleanup actions instead of project caches")
	includeClear := fs.Bool("include-clear", false, "with --global, also run clear rules")
	if code, ok := parse(fs, cleanUsage, args, stdout, stderr); !ok {
		return code
	}
	if *withGlobal {
		for _, name := range []string{"root", "no-mise", "include-active", "min-size"} {
			if flagGiven(fs, name) {
				fmt.Fprintf(stderr, "plonge clean: --%s does not apply with --global\n", name)
				return 2
			}
		}
		return runCleanGlobal(global.Options{Apply: *apply, IncludeClear: *includeClear}, opts.json, stdout, stderr)
	}
	if *includeClear {
		fmt.Fprintln(stderr, "plonge clean: --include-clear needs --global")
		return 2
	}
	if !checkRoots("clean", opts, stderr) {
		return 2
	}
	var floor int64
	if flagGiven(fs, "min-size") {
		var err error
		if floor, err = disk.ParseSize(*minSize); err != nil {
			fmt.Fprintf(stderr, "plonge clean: --min-size: %v\n", err)
			return 2
		}
	}
	res, inv, err := engine.Clean(context.Background(), engine.CleanOptions{
		Selection:     opts.selection(),
		Apply:         *apply,
		IncludeActive: *includeActive,
		MinSize:       floor,
	})
	if err != nil {
		fmt.Fprintf(stderr, "plonge clean: %v\n", err)
		return 1
	}
	if opts.json {
		err = report.WriteJSON(stdout, res)
	} else {
		for _, e := range res.Errors {
			fmt.Fprintf(stderr, "plonge clean: %s\n", e)
		}
		err = report.WriteClean(stdout, res, inv.Env.Home)
	}
	if err != nil {
		fmt.Fprintf(stderr, "plonge clean: %v\n", err)
		return 1
	}
	if res.Failed > 0 || len(res.Errors) > 0 {
		return 1
	}
	return 0
}

const protectUsage = `Usage: plonge protect [<dir>] [--note <text>]

Protect marks the Git checkout that holds <dir>, or the current directory,
so that scan and clean keep every project cache in it,
even while the service that runs from it is stopped.
The mark is a file named plonge-protect in the checkout's Git directory,
at the path that "git rev-parse --git-path plonge-protect" prints.
git clean does not remove it. A linked worktree has its own mark,
so a mark on a main checkout does not cover its linked worktrees.
With --note, the mark holds the note as its one line, of at most
200 characters, and scan and clean show it. Without --note, an existing
note stays. A note replaces the mark in one step, even when it is the same.
Protect prints the path of the mark.
Running protect again without --note changes nothing.
No option of clean overrides the protection. Run plonge unprotect <dir> to remove
the mark; a protect pattern in the rules file can still protect the checkout.

Options:
`

func runProtect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("protect", flag.ContinueOnError)
	note := fs.String("note", "", "keep `text`, one line, in the mark, such as the service name")
	dir, code, ok := parseDir(fs, protectUsage, args, stdout, stderr)
	if !ok {
		return code
	}
	setNote := flagGiven(fs, "note")
	if msg := checkNote(*note); msg != "" {
		fmt.Fprintf(stderr, "plonge protect: --note %s\n", msg)
		return 2
	}
	top, mark, err := scan.FindMark(context.Background(), dir)
	if err != nil {
		fmt.Fprintf(stderr, "plonge protect: %v\n", err)
		return 1
	}
	if err := writeMark(mark, strings.TrimSpace(*note), setNote); err != nil {
		fmt.Fprintf(stderr, "plonge protect: %v\n", err)
		return 1
	}
	home := mise.EnvFromOS().Home
	fmt.Fprintf(stdout, "Protected %s: mark at %s\n", report.Tilde(top, home), report.Tilde(mark, home))
	return 0
}

// checkNote returns why note cannot be a mark's note, or "".
func checkNote(note string) string {
	switch {
	case !utf8.ValidString(note):
		return "must be UTF-8 text"
	case strings.ContainsFunc(note, unicode.IsControl):
		return "must be one line, without control characters"
	case utf8.RuneCountInString(strings.TrimSpace(note)) > scan.NoteMax:
		return fmt.Sprintf("must be at most %d characters", scan.NoteMax)
	}
	return ""
}

// writeMark makes the mark, with the note when setNote is true.
// A new mark is created only when no file is there, with the mode that
// the umask leaves of 0644, as for any new file, so a protect without a note
// cannot replace a note that another protect writes at the same time.
// An existing mark of any type already protects the checkout,
// so writeMark changes it only to set the note, and only when it is a file;
// it replaces the file and keeps its mode.
func writeMark(mark, note string, setNote bool) error {
	body := ""
	if note != "" {
		body = note + "\n"
	}
	info, err := os.Lstat(mark)
	switch {
	case errors.Is(err, os.ErrNotExist):
		created, err := createMark(mark, body)
		if err != nil || created || !setNote {
			return err
		}
		// Another protect made the mark in the meantime; set the note on it.
		if info, err = os.Lstat(mark); err != nil {
			return err
		}
	case err != nil:
		return err
	case !setNote:
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cannot set the note: %s is not a regular file", mark)
	}
	return replaceFile(mark, body, info.Mode().Perm())
}

// createMark creates the mark with body, and reports false
// when a file is already there.
func createMark(mark, body string) (bool, error) {
	f, err := os.OpenFile(mark, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = f.WriteString(body)
	return true, errors.Join(err, f.Close())
}

// replaceFile writes body to a new file in the folder of path, with mode,
// and renames it to path, so that path is never a partial file
// and an existing file at path is replaced, not changed.
func replaceFile(path, body string, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.WriteString(body)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

const unprotectUsage = `Usage: plonge unprotect [<dir>]

Unprotect removes the mark that plonge protect made for the Git checkout
that holds <dir>, or the current directory, and prints its path.
Running it again changes nothing.
Then it applies the protect patterns in the rules file to the checkout's
paths that it can see: <dir>'s path to it, the path that Git prints, and the
physical path. It says whether a pattern still protects the checkout,
or which negation excludes it, and fails when it cannot tell.
A scan can still match a pattern for a path through another root.

Options:
`

func runUnprotect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("unprotect", flag.ContinueOnError)
	dir, code, ok := parseDir(fs, unprotectUsage, args, stdout, stderr)
	if !ok {
		return code
	}
	ctx := context.Background()
	top, mark, err := scan.FindMark(ctx, dir)
	if err != nil {
		fmt.Fprintf(stderr, "plonge unprotect: %v\n", err)
		return 1
	}
	env := mise.EnvFromOS()
	if _, err := os.Lstat(mark); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stdout, "No mark at %s\n", report.Tilde(mark, env.Home))
	} else if err := os.Remove(mark); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "plonge unprotect: %v\n", err)
		return 1
	} else {
		fmt.Fprintf(stdout, "Removed the mark at %s\n", report.Tilde(mark, env.Home))
	}
	rs, err := engine.LoadRules(env)
	if err != nil {
		fmt.Fprintf(stderr, "plonge unprotect: cannot tell whether a protect pattern still protects %s: cannot read the rules: %v\n", report.Tilde(top, env.Home), err)
		return 1
	}
	pattern, protected, checked, err := scan.PatternProtection(ctx, dir, rs.Protect)
	paths := make([]string, len(checked))
	for i, p := range checked {
		paths[i] = report.Tilde(p, env.Home)
	}
	// A scan through another path, such as a symlink, can still match a pattern.
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "plonge unprotect: cannot tell whether a protect pattern still protects %s: %v\n", report.Tilde(top, env.Home), err)
		return 1
	case protected:
		fmt.Fprintf(stdout, "Still protected %s: protect lists %s\n", report.Tilde(top, env.Home), pattern)
	case pattern != "":
		fmt.Fprintf(stdout, "Not protected by a pattern at %s: protect lists %s, which excludes it\n", strings.Join(paths, " or "), pattern)
	default:
		fmt.Fprintf(stdout, "No protect pattern matches %s\n", strings.Join(paths, " or "))
	}
	return 0
}

const mcpUsage = `Usage: plonge mcp

Serve the scan, clean, and disk tools over standard input and output (stdio).
`

func runMCP(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	if code, ok := parse(fs, mcpUsage, args, stdout, stderr); !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := mcpserver.Serve(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(stderr, "plonge mcp: %v\n", err)
		return 1
	}
	return 0
}

func flagGiven(fs *flag.FlagSet, name string) bool {
	given := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			given = true
		}
	})
	return given
}

func runCleanGlobal(opts global.Options, asJSON bool, stdout, stderr io.Writer) int {
	res, env, err := engine.CleanGlobal(context.Background(), engine.GlobalOptions{Options: opts})
	if err != nil {
		fmt.Fprintf(stderr, "plonge clean: %v\n", err)
		return 1
	}
	if asJSON {
		err = report.WriteJSON(stdout, res)
	} else {
		err = report.WriteGlobalClean(stdout, res, env.Home)
	}
	if err != nil {
		fmt.Fprintf(stderr, "plonge clean: %v\n", err)
		return 1
	}
	if res.Failed > 0 {
		return 1
	}
	return 0
}

const diskUsage = `Usage: plonge disk [--warn-below <size>]

Print free space on your home directory's volume.
With a nonempty --warn-below value, print a warning when free space is below
that size. Size and disk errors go to standard error and exit 0 in this mode.
Command-line syntax errors still exit 2.

Options:
`

func runDisk(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("disk", flag.ContinueOnError)
	warnBelow := fs.String("warn-below", "", "warn only when free space is below `size`, such as 20GiB")
	if code, ok := parse(fs, diskUsage, args, stdout, stderr); !ok {
		return code
	}
	// With a nonempty --warn-below value, size and disk errors exit 0.
	failed := 1
	if *warnBelow != "" {
		failed = 0
	}
	var floor int64
	if *warnBelow != "" {
		var err error
		if floor, err = disk.ParseSize(*warnBelow); err != nil {
			fmt.Fprintf(stderr, "plonge disk: %v\n", err)
			return failed
		}
	}
	home := mise.EnvFromOS().Home
	free, err := disk.Free(home)
	if err != nil {
		fmt.Fprintf(stderr, "plonge disk: %v\n", err)
		return failed
	}
	if *warnBelow == "" {
		fmt.Fprintf(stdout, "Free space on ~: %s\n", report.HumanBytes(free))
	} else if free < floor {
		fmt.Fprintf(stdout, "Warning: only %s free on ~, below %s. Run plonge scan to find caches.\n",
			report.HumanBytes(free), report.HumanBytes(floor))
	}
	return 0
}
