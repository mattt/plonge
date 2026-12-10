# Rule reference

See the [README](../README.md) for installation and a first run,
and [What Plonge covers](coverage.md) for tool coverage and known gaps.

## Project rules

Plonge has these default rules:

```toml
names = [".astro", ".build", ".gradle", ".mypy_cache", ".next", ".nox",
         ".parcel-cache", ".pytest_cache", ".ruff_cache", ".svelte-kit", ".tox",
         ".turbo", ".venv", ".zig-cache", "DerivedData", "__pycache__", "_build",
         "bin", "build", "dist", "node_modules", "obj", "target", "tmp/cache",
         "vendor/bundle", "venv", "zig-cache"]
quiet_hours = 24
tmpdir_age_hours = 24

# Do not scan inside these directories.
skip = [".cache", ".git", ".hg", ".jj", ".svn"]

# Match these names only when a listed project file is in the same directory.
# A project file can be a pattern, such as "*.csproj".
# For a path name, such as "vendor/bundle", the project file is beside
# the first name in the path.
[beside]
".zig-cache" = ["build.zig"]
_build = ["mix.exs"]
bin = ["*.csproj", "*.fsproj", "*.vbproj"]
build = ["build.gradle", "build.gradle.kts", "pyproject.toml", "settings.gradle",
         "settings.gradle.kts", "setup.py"]
dist = ["package.json", "pyproject.toml", "setup.py"]
obj = ["*.csproj", "*.fsproj", "*.vbproj"]
target = ["Cargo.toml", "pom.xml"]
"tmp/cache" = ["config.ru"]
"vendor/bundle" = ["Gemfile", "gems.rb"]
venv = ["pyproject.toml", "requirements.txt", "setup.py"]
zig-cache = ["build.zig"]

# Refuse a match that has an entry at one of these paths, relative to it.
[refuse_inside]
_build = ["*/rel", "*/lib/*/src"]
```

To add rules, write them to `$XDG_CONFIG_HOME/plonge/rules.toml`
(by default, `~/.config/plonge/rules.toml`).
Your `names`, `skip`, and `protect` add to the defaults.
A `beside` entry in your file replaces the default entry for that name,
and a `quiet_hours` value replaces the default.
For example:

```toml
names = [".cache"]
quiet_hours = 72
skip = ["third_party"]

[beside]
build = ["build.gradle", "build.gradle.kts", "meson.build", "pyproject.toml",
         "settings.gradle", "settings.gradle.kts", "setup.py"]
```

This `build` entry adds Meson projects that use a `build` directory.
It replaces the default entry, so it lists the default project files too.

A `refuse_inside` entry lists paths, relative to a matching directory,
that hold data a rebuild cannot restore.
The default entry protects a release that Mix or Rebar3 builds
in `_build/<env or profile>/rel`,
which can hold a generated Erlang cookie and earlier release versions,
and the dependency sources that Rebar3 keeps in `_build/<profile>/lib`,
where an edit has no Git data that Plonge can check:

```toml
[refuse_inside]
_build = ["*/rel", "*/lib/*/src"]
```

Plonge refuses a match that has an entry, a file or a directory,
at one of these paths, and lists it with the path that it found:

```console
Refused ~/code/app/_build: contains prod/rel, which refuse_inside "*/rel" protects
```

Plonge checks when it measures the cache and again right before deletion.
Separate the elements of a path with `/`.
Each element is a name or a [`filepath.Match`](https://pkg.go.dev/path/filepath#Match) pattern,
and cannot be empty, `.`, or `..`, or contain `\`.
Plonge does not follow a symlink to a directory on the way to a path,
and it refuses the match when it cannot read a directory on the way.
A `refuse_inside` entry in your file replaces the default entry for that name.

A `beside` project file can be a pattern, such as `*.csproj`,
in the syntax of Go's [`filepath.Match`](https://pkg.go.dev/path/filepath#Match).
A name that contains `*`, `?`, `[`, or `\` is a pattern;
a pattern matches any entry in the same directory, as a literal name does.

A name in `names` can be a path of directory names, such as `vendor/bundle`.
It matches a directory named `bundle` whose parent directory is named `vendor`;
the `vendor` directory itself is not a cache.
The whole path must be below the scanned root.
For a path, a `beside` project file must be in the directory that holds
the first name, here the directory that holds `vendor`.
`beside` and `refuse_inside` entries for a path use the whole path as their key,
such as `"vendor/bundle" = ["keep"]`.

The scan never enters a directory in `skip`.
This keeps out caches that are nested in a tool's own cache,
such as `__pycache__` inside a `.cache/uv` environment.
A name in both `names` and `skip` is reported as a cache and is not entered.
`.git`, `.hg`, `.jj`, and `.svn` cannot be added to `names`,
alone or as part of a path.

## Project discovery and activity

Plonge reads mise's loaded config records from `$MISE_STATE_DIR/tracked-configs`,
`$XDG_STATE_HOME/mise/tracked-configs`, or `~/.local/state/mise/tracked-configs`.
It skips global and system configs and unreadable or broken links.
A config counts as global when its folder is the home directory
or mise's config directory, compared also with symlinks resolved and by
identity on disk, so a config reached through a symlink to the home
directory, or one that is itself a symlink to a dotfiles checkout, is skipped.
`--root` adds a root, and `--no-mise` uses only the roots you give;
`--no-mise` requires at least one `--root`.
Plonge skips a root outside a Git work tree,
but still scans separately listed roots inside it.
Plonge works on physical paths: before it scans, it resolves each root's
symlinks, and it reports, measures, checks, and deletes caches
at the resolved paths.
Two roots that resolve to the same physical path are one root,
and a root inside another Git work tree root is covered by it,
also when one of them was given through a symlink.
Two roots that reach the same folder on disk by different physical paths,
such as a bind mount, or another case of the name on a file system
that ignores case, stay two roots, because each path can have
other checkouts around it; Plonge scans both and then treats each cache
that they share as one cache, as the next paragraphs describe.
Plonge skips a root that it cannot resolve for a reason other than
that it does not exist, such as a folder that it cannot read.
When a root was given through a symlink, the report says what it
resolved to, whether or not Plonge scanned it,
and `--json` lists the pair in `spellings` with `root` true:

```console
Roots: 1 scanned, 0 skipped
Resolved root ~/alias/app to ~/srv/app
```

`spellings` also lists each folder above a root whose path through
a symlink differs from its physical path, with `root` false,
so that a pattern can match a checkout through any of those folders.

Plonge also uses each given path to find Claude Code activity,
to match `protect` patterns, and to match the paths on command lines
when it checks which caches running processes use.

Plonge skips a root as "not in a Git work tree" only when Git shows that it is not
in one. When Git fails, as when it refuses a checkout that another user owns,
Plonge skips the root with Git's error and does not let that root cover
the roots inside it; their caches are then kept, as
[Protected checkouts](#protected-checkouts) describes.

When two roots reach one cache, Plonge decides about it once,
by the identity of its folder on disk: a running process that uses
the cache through any path keeps every copy, Plonge measures and counts
it once, and `clean` selects it once, in the root that is least ready
for cleanup: a busy root, else one with unknown activity,
else the one with the newest activity.
Plonge also compares the working directory of each Paseo agent
with a root by identity, so an agent that works in the root
through another path still makes it busy.
Nested repositories use their own Git checks but share the root's activity status.
The scan does not follow directory symlinks or enter a matched cache.
Project cleanup can make read-only files and directories writable to remove them.

Activity includes the modification time of the root's Git HEAD log,
or of `HEAD` if the log is unavailable,
and Claude Code transcript times under `~/.claude/projects/`
or `$CLAUDE_CONFIG_DIR/projects`.
The newest available time wins.
Uncommitted edits and builds do not update the Git activity time,
so a quiet status does not prove that a project is unused.

Claude transcript matching includes the root and its descendants.
Encoded names can also match a sibling such as `app-two` for a root named `app`;
this can only make the root appear more active.
A missing or unreadable transcript directory is reported as a skipped source.

## Caches that a running process uses

A service or a long-running command does not update the Git HEAD log
or a transcript, so its project can look quiet while it runs.
Plonge refuses a project cache that a running process uses,
whatever the project's activity, and `--include-active` does not override it.
A process uses a cache when one of these is at or below the cache's path:

- a file that the process has open, or a library that it maps
- its working or root directory
- its executable
- a path on its command line

A command-line word counts when it is an absolute path,
or a relative path with a `/`, which Plonge joins to the process's working directory.
In a word such as `--config=path`, the text after the first `=` counts.
Plonge reads command lines because the executable alone can miss a cache:
a virtual environment's `bin/python` is a symlink to the base interpreter,
so a process started from `.venv/bin/python` runs the interpreter's file,
and only its command line names `.venv`.
Command-line paths are not resolved through symlinks for the same reason.
So that a process that names a cache through a root given through a symlink,
such as `/alias/app/.venv/bin/python` for `/srv/app/.venv`, still counts,
Plonge checks each cache at its physical path and at its path through
each root that you or mise gave, both when it lists caches and before
each deletion.
A cache path that is or is inside a symlink
also matches the paths at its resolved location.

On macOS, Plonge takes one list of processes for each scan,
with one `lsof` call for the open files, working directories, and executables
of the current user's processes, and one `ps` call for the command lines of all processes.
On Linux, it reads `exe`, `cwd`, `root`, `fd`, `maps`, `cmdline`, and `comm`
in `/proc/<pid>/` and does not need `lsof`.
`clean --apply` takes another list before the first deletion,
and takes a new one before a later deletion
only when the last one is more than 10 seconds old.
A cache that a process uses at that check is skipped.

The report lists each refused cache and the first process that uses it,
with the number of other processes:

```console
Refused ~/code/web/node_modules: in use by node (PID 911), which has esbuild/bin/esbuild open, and 2 more
```

With `--json`, the entry in `refused` also has `processes`,
a list of objects with `pid`, `name`, `user`, `use`, and `path`.
`use` is `runs`, `open`, `cwd`, `root`, `args`, or `under`,
and `path` is the path that the process uses.
On macOS, Plonge runs `lsof` in the C locale and decodes the escaped forms
that it prints for bytes outside printable ASCII, such as `\xc3\xa9` for `é`.
`lsof` prints a control character such as 0x01 as `^A`,
which is also how a name with the two characters `^A` reads,
so Plonge cannot tell which one the name holds.
For such a name, `use` is `under`, and `path` is the deepest folder that
Plonge can decode; every cache at, above, or below that folder counts as in use.
When such a name is in the process's working directory,
Plonge still joins a relative path on its command line
whose `..` components lead back to the folder that it can decode,
such as `../../shared/.venv/bin/python` from `/srv/jobs/odd^A`;
a relative path that stays below the name that it cannot decode
has the `under` use of that folder.

If Plonge cannot list the processes,
because `lsof` or `ps` is missing, fails, or takes more than 30 seconds,
or because `/proc` cannot be read,
the activity source `processes` fails and every project counts as busy.
Before a deletion, a failed list skips the cache.
No option overrides this,
because a missing tool does not show that no process uses a cache.

The check has these limits:

- It does not see a service that is stopped when Plonge runs,
  a timer or cron job that starts later,
  or a process that starts after the last check.
- It does not see a process that names no path in the cache and holds nothing open there,
  such as `python` run from an activated environment,
  or a script that Node.js read and closed.
- Without root, Plonge cannot read another user's open files,
  working directory, or executable,
  so it sees another user's process only through its command line.
  On Linux, `/proc` mounted with `hidepid` hides those processes.
- On macOS, `ps` joins the words of a command line with spaces,
  so a path with a space in it can be missed.

Global rules do not use this check,
except the [temporary directory rule](#temporary-directory).

## Protected checkouts

The process check does not keep a service's caches
while the service restarts, crashes and waits to start again, or deploys,
because then no process holds its files.
To keep them, protect the service's Git checkout with a mark,
or list a pattern that matches the checkout in your rules file.
Plonge keeps every project cache in a protected checkout,
whatever the project's activity.
`--include-active` and the other `clean` options do not override this.

### Marks

`plonge protect [<dir>]` marks the checkout that holds `<dir>`,
or the current directory, and prints the path of the mark:

```console
$ plonge protect /srv/bot --note bot.service
Protected /srv/bot: mark at /srv/bot/.git/plonge-protect
```

The mark is a file named `plonge-protect` in the work tree's own Git directory,
the path that `git rev-parse --git-path plonge-protect` prints:
`.git/plonge-protect` in a main checkout,
and `.git/worktrees/<name>/plonge-protect` in the main repository
for a linked worktree.
Plonge asks Git for that directory as an absolute path
with symlinks resolved, so the report can show the mark in that form.
`git clean` does not remove the mark, because it is in the Git directory.
A mark on a main checkout does not cover its linked worktrees;
protect each worktree that a service runs from.

With `--note`, the mark holds the note as its one line,
and the report shows it.
A note is UTF-8 text of at most 200 characters, without control characters.
Plonge reads at most 800 bytes of a mark, shows only its first line,
leaves out control characters and incomplete characters,
and cuts the note after 200 characters.
Running `plonge protect` again without `--note` keeps the note.
To set a note on an existing mark, Plonge writes a new file beside the mark
and renames it over the mark, so the mark is never a partial file;
it does so even when the note is the same, and keeps the mark's mode.
A first mark is created as any new file is, with the mode
that your umask leaves of `0644`.

`plonge unprotect [<dir>]` removes the mark and prints its path,
then says whether the checkout is still protected:

```console
$ plonge unprotect /srv/bot
Removed the mark at /srv/bot/.git/plonge-protect
Still protected /srv/bot: protect lists /srv/*
```

`unprotect` applies the patterns to the paths of the checkout that it can see:
the directory as you gave it, the path that Git prints, and the physical path.
When a negation decides for those paths, it names the negation;
when no pattern matches, it names the paths:

```console
$ plonge unprotect /srv/bot
Removed the mark at /srv/bot/.git/plonge-protect
Not protected by a pattern at /srv/bot: protect lists !/srv/bot, which excludes it
$ plonge unprotect /srv/web
No mark at /srv/web/.git/plonge-protect
No protect pattern matches /srv/web
```

A scan can still match a pattern for another spelling of the checkout,
through a root given through a symlink, which `unprotect` does not see.

Both commands need a directory in a Git work tree.
Running `plonge protect` again without `--note`,
or `plonge unprotect` again, changes nothing.
When `unprotect` cannot read the rules or ask Git about the checkout,
it says that it cannot tell whether a pattern still protects the checkout,
and exits with status 1.
They run Git in `<dir>` as given, so the file system follows its symlinks
and `..` elements in order: `link/..` is the parent of the link's target.
`protect` without `--note` creates a mark only when none is there,
so it cannot replace a note that another `protect` writes at the same time.
The MCP server has neither command.

Plonge does not parse the mark, and it fails closed:
a checkout is unprotected only when `lstat` reports that the mark does not exist.
A mark that is a directory, a symlink, or a named pipe,
or that Plonge cannot check, protects the checkout.
Plonge reads a note without following a symlink or waiting on a named pipe,
and only from a regular file.

### Patterns

To protect checkouts that do not exist yet, such as each new release,
list patterns in `protect`:

```toml
protect = ["/srv/**", "!/srv/scratch", "!/srv/*-test", "bot"]
```

This protects every checkout under `/srv` except `/srv/scratch`
and the checkouts directly in `/srv` whose names end in `-test`,
such as `/srv/api-test`, and any checkout named `bot`.
`!/srv/*-test` does not unprotect `/srv/team/api-test`,
because `*` does not match `/`; `!/srv/**/*-test` does.

A pattern follows the rules of `.gitignore`:

- `*` matches any characters except `/`, and `?` matches one byte,
  so a character that UTF-8 writes in two bytes, such as `é`, needs `??`.
- Matching is case-sensitive, whatever Git's `core.ignoreCase` setting:
  `/srv/App` does not match `/srv/app`, even on a file system that treats
  them as the same folder. Write the pattern with the case of the path
  that the scan finds, or use a class such as `/srv/[Aa]pp`.
- `[...]` matches one byte of a set, such as `[abc]`,
  a range, such as `[0-9]`, or a POSIX class, such as `[[:alpha:]]`.
  The POSIX classes hold the same ASCII bytes as Git's,
  so no class matches a byte of a non-ASCII character such as `é`,
  and `[[:space:]]` matches space, tab, newline, and carriage return.
  `[!...]` and `[^...]` match a character that is not in the set.
  As in Git, a range is a range only from a lower to a higher character:
  `[i-a]` matches only `i`.
  `\` makes the next character literal.
- `**`, or more `*`, as a whole path element matches zero or more folders;
  at the end, as in `/srv/**`, it matches every folder inside
  and not the folder itself.
- A pattern that starts with `/` matches the whole path from the root:
  `/srv/*` matches `/srv/bot` and not `/srv/bot/api` or `/srv`,
  and `/srv/app` does not match `/srv/app2`.
- A pattern with no `/`, other than a trailing one, matches a folder name
  at any depth: `bot` matches `/srv/bot` and `/home/u/code/bot`.
- A pattern that starts with `!` is a negation.
  The last pattern that matches a checkout decides:
  a plain pattern protects it, and a negation leaves it unprotected.
  Use `\!` for a name that starts with `!`.

One rule differs from `.gitignore`.
Git cannot re-include a file when a pattern excludes its parent folder,
but each protect pattern matches a checkout's own top-level folder,
and patterns never apply to what is inside a matched folder.
So with `protect = ["/srv/a", "!/srv/a/b"]`,
the checkout `/srv/a/b` is not protected by a pattern,
and a scan from the root `/srv/a/b` can select its caches.
A scan from the root `/srv/a` still keeps them,
because a cache is protected when any checkout between the root and the cache
is protected, as [How Plonge applies protection](#how-plonge-applies-protection) describes,
and `/srv/a` is.
In the same way, `/srv/app` does not protect a separate checkout
inside `/srv/app` when the scan starts in that checkout.
To protect a folder and every checkout inside it,
list both, such as `/srv/app` and `/srv/app/**`.

A negation removes only the protection of patterns.
A mark always protects its checkout, whatever the patterns say,
and a checkout that a negation leaves unprotected gets no `Protected` line.

Each entry must start with `/` or `!/`, or be a name without `/`,
with or without `!`.
Plonge rejects the rules file when an entry is another relative path,
such as `srv/*`, `**/bot`, or `~/srv`, has `.` or `..` as an element,
or has an unterminated `[` or `\`, or an unknown POSIX class,
which Git would never match.
It also rejects an entry that starts with `#`, which `.gitignore` reads
as a comment; use `\#` for a name that starts with `#`.
As Git does, it removes spaces at the end of an entry
unless a `\` escapes them, so `"/srv/app "` is `/srv/app`
and `"/srv/app\\ "` matches a folder whose name ends in a space.
It removes a trailing `/` and repeated slashes.
It keeps the order of the entries and removes an entry
that appears again later, which does not change what the list protects.
Your entries come after the defaults, which have none.

Plonge applies the patterns to each spelling of the checkout's
top-level folder that it knows: its physical path,
and the same folder through each root that you or mise gave,
even a root that holds no caches.
For a root given as `/alias/app`, where `/alias` is a symlink to `/srv`,
the checkout `/srv/app` is also `/alias/app`,
a checkout at `/srv/app/vendor/lib` is also `/alias/app/vendor/lib`,
and a root given as `/alias/app/docs`, or as `/alias/app/manual`
where `manual` is a symlink to `docs`, makes `/srv/app` also `/alias/app`:
Plonge compares each folder of the given path with the checkout by
its identity on disk, not by its name.
The checkout is protected when the patterns protect any spelling.
A pattern matches a spelling only when a root that you or mise gave
supplies it: `protect = ["/alias/app"]` keeps the caches of `/srv/app`
when you scan `/alias/app`, alone or with `/srv/app`,
but not when you scan only `/srv/app`.
If Plonge cannot resolve the folder, or cannot compare a folder of a given
root with it, for a reason other than that it does not exist,
it protects the checkout, because a spelling that it missed might match.

### How Plonge applies protection

A cache is protected when a checkout that holds it is protected:
its root's checkout, a checkout around the root, found from a `.git` entry
in the root or a folder above it, or a checkout nested between the root
and the cache. So a protected checkout also keeps the caches of a root
that starts inside it, in a checkout of its own nested in it or not.
Plonge looks at every folder with a `.git` entry from the root up,
not only at the checkout that Git names for the root, because Git can
name another one, as when a checkout's `HEAD` is damaged.
When Git cannot use a `.git` entry in such a folder, or names another folder
as the checkout there, Plonge cannot tell whether that checkout is protected,
so it keeps the cache, with the error in the `Protected` line.
When two roots reach one cache, Plonge keeps it in both
if any chain of checkouts that a root found around it is protected,
and before a deletion it finds each of those chains again.
Plonge checks this first, after Git reports the cache as ignored
and before it measures the cache or checks running processes.

Right before each deletion, as its last check, after the slower Git
and SwiftPM checks, Plonge reads the rules file again, asks Git again
for the checkout that holds the root and the checkouts around it,
looks again for each nested checkout between the root and the cache,
checks again the checkouts that other roots found around the same cache,
and checks again the SwiftPM dependency checkouts in the cache.
It skips the cache when it cannot read the rules or find the checkouts,
when the checkouts are not the ones of the scan,
when a SwiftPM dependency checkout appeared, disappeared,
or is a different repository than at the scan,
or when one of them is protected now.
Plonge lists the SwiftPM checkouts again after it reads the rules,
so a dependency added during the checks counts.
Plonge compares a checkout by its paths and by the identity on disk
of its folder and Git directory, so a different repository
at the same path is not the checkout of the scan.
The patterns apply in this check, too, to every spelling of each checkout,
including the SwiftPM dependency checkouts.

A SwiftPM `.build` or `DerivedData` folder can hold dependency checkouts
that Plonge would otherwise allow, as
[Swift Package Manager checkouts](#swift-package-manager-checkouts) describes.
Plonge refuses the folder when a mark or a pattern protects one of those checkouts,
and lists it in `refused`:

```console
Refused ~/code/app/.build: contains a Git repository at checkouts/dep that is protected: mark at /Users/u/code/app/.build/checkouts/dep/.git/plonge-protect
```

The report has one line for each protected checkout,
with the number of caches kept, which Plonge does not measure,
the note in parentheses, and the mark or the pattern:

```console
Protected /srv/bot: 14 caches kept (bot.service); mark at /srv/bot/.git/plonge-protect
Protected /srv/api (as /alias/api): 3 caches kept; protect lists /alias/*
Run `plonge unprotect <dir>` to remove a mark; a protect pattern can still protect the checkout.
```

The line names the checkout's physical folder,
and in parentheses the other spellings through which you or mise gave a root.
When two scanned roots hold caches of the same checkout,
there is one line, and each cache counts once.
`clean` prints the last line once when a mark that Plonge found protects a checkout;
it does not print it for a pattern, which `unprotect` does not remove,
or for a mark that Plonge could not check.
Protected caches are not in the totals or in `refused`.
With `--json`, the report has a `protected` list of objects
with `repository`, the checkout's physical folder, which the line shows,
`spellings`, its other spellings, when there are any,
`project`, the first scanned root that holds one of its caches,
which is above the checkout when the checkout is nested in that root,
`mark` or `pattern`, `note`, and `caches`.
When Plonge cannot tell whether a checkout is protected,
the object has `error`, with `mark` when Plonge could not check the mark,
and the line ends with the error.

Global rules, including the [temporary directory rule](#temporary-directory),
do not read marks or patterns.
Protection applies to a whole checkout; it does not protect a single cache.

## Caches that hold a Git repository

An ignored cache can contain a dependency cloned from Git,
with commits or edits that the enclosing repository cannot see.
Plonge refuses a cache with a `.git` entry of any type at any depth,
or a Git directory at any depth.
A Git directory holds `HEAD` beside `objects` and `refs`, as a bare clone does,
or beside a `commondir` or `gitdir` entry, as a linked worktree's
Git directory in `.git/worktrees/<name>` does.
Git's repository layout documentation (`gitrepository-layout`) describes
these files: such a directory can share its objects and refs
with another repository and have none of its own.
Plonge looks up `.git` and `HEAD` in each folder by name,
so the volume's own name matching decides, as it does for Git:
on a case-insensitive volume, such as the default on macOS,
a `.GIT` folder or a `head` file counts.
When the path that Plonge checks is itself such an entry,
as an entry of the temporary directory can be,
Plonge looks up `.git` and `HEAD` in the folder that holds it
and refuses the path when the lookup finds it, by device and inode.
Plonge also refuses the cache when it cannot look up `.git` or `HEAD`
in a folder, or one of the other names beside a `HEAD`,
for a reason other than a missing entry,
because that entry could make the folder a Git repository or a Git directory.
It also refuses a cache with a directory it cannot read,
because that directory could hide a repository.
It checks while measuring the cache and again before deletion,
without following symlinks.

The report lists each refused cache and its reason, outside the totals:

```console
Refused ~/code/app/node_modules: contains a Git repository at some-dep
```

With `--json`, each entry in `refused` has `path`, `project`, `rule`, and `reason`.
The only exception is the clones that Swift Package Manager manages,
as [described below](#swift-package-manager-checkouts).
This protection also applies to worktrees with a `.git` file.
npm, pnpm, and Yarn 1 remove `.git` when installing packages from Git,
so those packages are not refused for that reason.

## Swift Package Manager checkouts

Swift Package Manager keeps a clone of each remote dependency
in `.build/checkouts/<identity>`
and a bare clone in `.build/repositories/<name>`.
`swift package resolve` makes both again at the commits in `Package.resolved`.
For a `.build` directory beside `Package.swift`,
Plonge does not refuse these repositories when SwiftPM can make them again:

- A bare clone directly in `repositories` must be bare,
  have no linked worktrees, and have one remote, `origin`,
  set up as a mirror of a `location` that a pin in `Package.resolved` names.
  Two URLs with a scheme or an scp-style host, such as `git@host:path`,
  can match byte for byte after removal of one trailing slash from each.
  For remote URLs and scp-style addresses in ASCII, including percent escapes,
  one spelling can also add a lowercase `.git` suffix to the repository name.
  After percent-decoding, the remaining repository name must be nonempty,
  contain only ASCII characters, and have no `.git` suffix in any case.
  The rest of the address must match byte for byte, including the host, port,
  query, and fragment, with one optional trailing slash on each path.
  The `.git` alias requires the same SwiftPM canonical URL and the folder
  name and hash that SwiftPM computes from the pin's location.
  A `file://` URL keeps its `.git` suffix.
  Two absolute paths must resolve, through symlinks, to the same directory.
  Plonge refuses a relative path in either one.
  No commit may be held only by its reflogs.
- A checkout directly in `checkouts` must have a `.git` directory,
  not a `.git` file or symlink, and one remote, `origin`,
  that is an accepted bare clone in the same cache.
  Its `HEAD` must be the commit that `Package.resolved` pins for its identity,
  which is the name of its folder in lower case,
  and `git status` must show no changed, untracked, or ignored files.
  A folder that holds only folders does not count, even when it is ignored,
  such as the empty `.swiftpm/xcode` folder that Xcode makes in a checkout.
  A folder that holds a file, a symlink, a named pipe, or another repository
  still counts, and so does an ignored folder with more than 1,000 entries.
  It must have no stash, no linked worktrees,
  no files marked assume-unchanged or skip-worktree,
  and no reflog entry for a push to `origin`.
  Every commit in it must be in `HEAD`, in `refs/remotes/origin`,
  or in a tag that the bare clone holds at the same object.
  A local branch, a tag that only the checkout has,
  or a reflog does not count.

SwiftPM also runs `git submodule update --init --recursive` in each checkout,
so a dependency with submodules, such as GRDB.swift, has more repositories:
Git keeps each submodule's Git directory in the checkout's `.git/modules/<name>`
and writes a `.git` file that names it in the submodule's folder.
Plonge does not refuse a submodule of an accepted checkout
when `swift package resolve` can make it again:

- `.gitmodules` at the checkout's `HEAD` must give the submodule's path
  one name and one URL.
  The `.git` file must name `.git/modules/<name>` in the checkout,
  and that Git directory must have no linked worktrees
  and a `core.worktree` value that names the submodule's folder.
- Its `HEAD` must be the commit that the checkout's `HEAD` records for its path.
- It must pass the checkout's checks for changed, untracked, and ignored files,
  a stash, files marked assume-unchanged or skip-worktree,
  and a reflog entry for a push to `origin`.
- Its one remote, `origin`, and `submodule.<name>.url`
  in the checkout's configuration must be the URL in `.gitmodules`,
  compared as a bare clone's origin is compared with a pin's `location`.
  Plonge compares the values as written.
  Git stores a URL before it applies a `url.<base>.insteadOf` setting,
  so a rewritten URL still matches,
  and a relative URL in `.gitmodules` is refused.
- Every commit in it must be in `HEAD` or in `refs/remotes/origin`.
  A submodule has no bare clone to compare its tags with,
  so a tag, a local branch, or a reflog does not count.
- A submodule of the submodule must pass the same checks,
  with the submodule in place of the checkout.

A submodule that is not initialized has no Git directory,
and `git status` does not look inside its folder,
so Plonge refuses the checkout when that folder holds a file.
It also refuses a Git directory in `.git/modules` that no submodule uses,
as `git submodule deinit` leaves one,
and a `.git` file that is not part of a submodule that passes these checks.

Plonge refuses the `.build` directory for any other Git repository in it,
including a repository inside a checkout that is not such a submodule,
and a Git directory with a `commondir` or `gitdir` entry,
such as the Git directory of a checkout's linked worktree.
The reason names the path:

```console
Refused ~/code/app/.build: contains a Git repository at checkouts/swift-nio that has changed, untracked, or ignored files
Refused ~/code/app/.build: contains a Git repository at checkouts/GRDB.swift/SQLiteCustom/src that has commits that only its local branches, tags, or reflogs hold
```

When `git status` in a checkout reports a submodule,
because the submodule has a changed or untracked file or is at another commit,
the reason names the checkout.

Plonge reads `Package.resolved` versions 2 and 3, which key pins by package identity.
It refuses a checkout when it cannot read the file,
including a file in the version 1 format.
It runs Git with the same environment as its other Git checks,
names each repository explicitly, and sets every `git status` option
that configuration could otherwise change.
It checks when it measures the cache and again right before deletion.

These checks run offline, so they cannot tell a commit that someone pushed
into a bare clone from one that SwiftPM fetched.
Plonge reads only the reflogs of the checkout's `refs/remotes/origin` refs,
where a branch push leaves an entry.
A tag push leaves no entry there, so a local tag pushed from the checkout
to its bare clone is not detected, and neither is a push into the bare clone
from a repository outside the cache.
A SwiftPM mirror set in `.swiftpm/configuration/mirrors.json`
clones a URL that differs from the pin's `location`, so its clone is refused.
A submodule's origin is outside the cache,
so Plonge cannot tell whether a commit in its `refs/remotes/origin` refs
is still at that origin, or was put there without a push.

A `DerivedData` directory beside `Package.swift`,
such as one that `xcodebuild -derivedDataPath DerivedData` makes,
has the same layout in `SourcePackages`, and Plonge checks it the same way.
A `DerivedData` directory beside an Xcode workspace or project
has the same layout, but Xcode keeps the pins inside the workspace or project:

- `<name>.xcworkspace/xcshareddata/swiftpm/Package.resolved` for a workspace.
- `<name>.xcodeproj/project.xcworkspace/xcshareddata/swiftpm/Package.resolved`
  for a project.

When `Package.swift` is not beside `DerivedData`
and exactly one workspace is, Plonge checks the clones against its pins.
When no workspace is beside `DerivedData` and exactly one project is,
Plonge checks them against the project's pins.
A workspace takes precedence over any projects beside it.
Plonge refuses the directory when it holds package clones and
two or more workspaces, or no workspace and two or more projects, are beside it,
because it cannot tell which one the clones belong to:

```console
Refused ~/code/app/DerivedData: contains a Git repository at SourcePackages/checkouts/dep, and its folder holds more than one Xcode project and no workspace, so no one Package.resolved pins it
```

It also refuses the directory when the chosen `Package.resolved`
is missing or cannot be read,
or when its pins do not name each clone, as for `.build`.

`swift package reset` removes `.build`;
`swift package clean` removes only the build output and keeps the checkouts.

## Sizes and freed space

After `--apply`, the report gives two numbers:

```console
Estimated freed: 29.5 GiB (from cache sizes)
Free space on ~ grew by 14.0 GiB, from 80.1 GiB to 94.1 GiB; other processes and snapshots can change it
```

The estimate adds up the sizes of the caches that Plonge deleted or cleaned,
measured as this section describes.
The second line is the change in free space on your home directory's volume,
which Plonge reads before the first deletion and after the last one.
It is what became available on that volume, but other processes
write and delete files at the same time,
and caches on another volume do not change it.
With `--json`, `home_volume` has `free_before`, `free_after`, and `gained_bytes`,
or an `error` when Plonge cannot read free space.
Dry runs do not have these values.

A size is the space that deleting the cache would free,
as well as Plonge can measure it.
On Unix, sizes use allocated blocks and count a hard-linked file once per cache.
On other platforms, sizes use file lengths.

On macOS, a file can be a clone that shares its blocks with other files,
as when uv clones files from its cache into a virtual environment,
or when a snapshot, such as a Time Machine local snapshot, keeps them.
Deleting such a file frees only the blocks that no other file
or snapshot uses.
So on macOS, Plonge counts a file's private size,
which APFS reports through `getattrlist` (`ATTR_CMNEXT_PRIVATESIZE`),
in place of its allocated blocks.
When a file and all of its full clones are in the same cache,
Plonge also counts the blocks that they share, once,
because deleting the cache frees them.
That count includes blocks that a snapshot also keeps,
and blocks that the family shares with a clone that was changed after it was made,
which APFS no longer counts as a full clone.
Deleting the cache does not free those blocks,
so its size can be larger than the space that it frees.
This count is never larger than the allocated blocks.
A compressed file, and a file on a volume that does not report a private size,
use allocated blocks.
For these reasons, a size on macOS can be smaller than what `du` reports.

Files linked elsewhere, snapshots on other systems, and changes during cleanup
can affect how much space becomes available.
Global size totals can also overlap.
Use `plonge disk` to check free space on your home directory's volume.

## Global caches

Global caches are stored outside projects.
Plonge uses cleanup commands from their tools,
plus built-in rules for Xcode build data on macOS
and for the [temporary directory](#temporary-directory).
A rule for a cache without a cleanup command,
or whose command also removes user state,
can delete the contents of its path instead,
as `zig-global-cache` does for Zig, `rubygems-cache` does for RubyGems,
and as the Deno, Cargo, Gradle, Maven, `hex-packages`, and `rebar3-hex` rules do.
`plonge scan --global` adds each rule's path, size, kind, and cleanup action.

```console
plonge scan --global
plonge clean --global
plonge clean --global --apply
plonge clean --global --apply --include-clear
```

`plonge clean --global` works only on global caches and leaves your projects alone.
By default it lists the commands as a dry run.
`--apply` runs eligible actions, estimates the space freed,
and reports the change in free space on your home directory's volume,
as [Sizes and freed space](#sizes-and-freed-space) describes.
Global cleanup does not use the project activity or Git checks,
except that a `delete_contents` rule refuses a path
that is in or holds a Git repository.
It cannot be combined with `--root`, `--no-mise`, `--include-active`, or `--min-size`.
Lookup and check commands run even during a scan or dry run.

Each rule has a kind.
A `prune` rule uses the tool's policy to select unused or stale data.
For example, `mise cache prune` uses cache age.
A `clear` rule can remove cached data still in use
and requires `--include-clear`.
Later commands may need to download dependencies or rebuild files.
Neither kind guarantees that the whole reported size will be freed.

For most prune rules, the size is the size of the whole cache,
and the tool's policy selects which part of it to remove,
so the space that a prune frees can be much smaller.
`scan --global` and `clean --global` mark such a size `(whole cache)`,
and with `--json`, the rule has `"whole_cache": true`.
A prune rule that lists what it removes, as `mise-tools` does,
`xcode-derived-data`, and `tmpdir` report the size of what they would remove instead,
without the mark.
A clear rule's size is the size of its cache, without the mark.

| ID | Kind | Action |
| --- | --- | --- |
| `mise-tools` | prune | `mise prune --tools --yes` |
| `mise-cache` | prune | `mise cache prune` |
| `uv` | prune | `uv cache prune` |
| `pnpm` | prune | `pnpm store prune` |
| `go-modules` | clear | `go clean -modcache` |
| `go-build` | clear | `go clean -cache` |
| `cargo-registry` | clear | Built-in deletion of the contents of `registry` in the Cargo home |
| `npm` | clear | `npm cache clean --force` |
| `bun` | clear | `bun pm cache prune` (Bun 1.4.4 or later) |
| `deno-remote`, `deno-npm`, `deno-gen` | clear | Built-in deletion of the contents of Deno's module, npm, and TypeScript caches |
| `yarn` | clear | `yarn cache clean` (Yarn 1) |
| `yarn-berry` | clear | `yarn cache clean` (Yarn 2 and later) |
| `pip` | clear | `pip cache purge` |
| `homebrew` | clear | `brew cleanup --prune=all` |
| `nuget-packages` | clear | `dotnet nuget locals global-packages --clear` |
| `nuget-http-cache` | clear | `dotnet nuget locals http-cache --clear` |
| `swiftpm-macos` | clear | `swift package purge-cache` (macOS) |
| `swiftpm-linux` | clear | `swift package purge-cache` (Linux) |
| `xcode-derived-data` | prune | Built-in deletion of stale Xcode build directories (macOS) |
| `tmpdir` | prune | Built-in deletion of stale entries in the temporary directory (macOS and Linux) |
| `zig-global-cache` | clear | Built-in deletion of the contents of Zig's global cache |
| `hex-packages` | clear | Built-in deletion of the contents of `~/.hex/packages` |
| `rebar3-hex` | clear | Built-in deletion of the contents of `~/.cache/rebar3/hex` |
| `rubygems-cache` | clear | Built-in deletion of the contents of RubyGems' gem cache, except Bundler's clones of Git sources in `bundler` |
| `gradle-caches` | clear | Built-in deletion of the contents of `caches` in the Gradle user home |
| `maven-repository` | clear | Built-in deletion of the contents of `~/.m2/repository`, refused when it holds an artifact that `mvn install` put there |

Plonge runs a tool through `mise exec --`
when `mise which` finds it from your home directory,
and otherwise from `PATH`, passing over mise's shims.
It runs commands from your home directory, without a shell.
A rule whose tool is missing is skipped and reported.
Project-specific tool settings may therefore differ from those used for cleanup.
The SwiftPM rules add `--scratch-path`, relative to the home directory,
so that `purge-cache` writes its `.build` marker files
in SwiftPM's cache directory and does not create `~/.build`.

mise does not count a tracked config that it cannot load,
so a prune can remove a version that such a config pins.
Plonge runs `mise prune --tools --dry-run` first,
and skips `mise-tools` when mise reports that it cannot load
a tracked config that may still exist.
The report and the JSON list those configs.
When the check passes, `mise-tools` reports the size of the versions
that mise lists as removable,
and the report names them.
The names and sizes come from `mise ls --prunable --json`.
That command and the dry run are separate calls; their results can change.
If the list command fails, Plonge reports the size of mise's installs
directory and adds a note.
Plonge also measures that directory to estimate the space freed.
It uses `$MISE_INSTALLS_DIR`, or the `installs` directory
in the data directory that `mise doctor --json` reports,
so a custom `MISE_DATA_DIR` is followed.
If mise cannot report its data directory,
Plonge uses the rule's `path`, `~/.local/share/mise/installs` by default,
and adds a note.

On macOS, a built-in rule, `xcode-derived-data`, selects stale Xcode build data.
Xcode has no prune command,
so Plonge deletes only a directory in `~/Library/Developer/Xcode/DerivedData`
whose XML `info.plist` names an absolute `WorkspacePath` that no longer exists.
It keeps a directory without a readable `WorkspacePath`,
and a directory whose workspace is on a volume that is not mounted.

A stale directory usually holds the package clones that Xcode's SwiftPM keeps
in `SourcePackages`, which Xcode makes again when the workspace resolves.
Plonge allows them under the
[SwiftPM conditions](#swift-package-manager-checkouts),
except the checks against `Package.resolved`,
because the workspace that held the pins is gone:
a bare clone directly in `SourcePackages/repositories`
can mirror any origin,
and a checkout directly in `SourcePackages/checkouts`
can be at any commit that its `refs/remotes/origin` refs
or the tags that its bare clone also holds already hold.
A submodule of such a checkout must pass the same checks as in a project,
because they do not use the pins.
A commit at the checkout's `HEAD` that no such ref holds is refused,
whether `HEAD` is detached or on a local branch.
Plonge refuses a stale directory that holds any other Git repository,
a clone that fails the other conditions, or a directory that it cannot read.
It checks again right before it deletes each directory,
and the outcome's size and action then count only the directories
that pass that check.
The report lists each refused directory and its reason
after the rule's action, and in `refused_folders` in JSON output;
its size is not in the rule's size, and it is not counted in the action:

```console
Refused ~/Library/Developer/Xcode/DerivedData/App-abc: contains a Git repository at SourcePackages/checkouts/dep that has changed, untracked, or ignored files
```

You can add a rule, or replace a default with the same `id`,
in `rules.toml`:

```toml
[[global]]
id = "mise-tools"
tool = "mise"
path = "~/.local/share/mise/installs"
clean = "mise prune --tools --yes"
kind = "prune"
check = "mise prune --tools --dry-run"
check_env = ["MISE_QUIET=0", "MISE_LOG_LEVEL=info"]
refuse = 'error loading tracked config file (?P<path>.+)$'
refuse_reason = "tracked configs that mise cannot load"
targets = "mise ls --prunable --json"

[[global]]
id = "mytool"
tool = "mytool"
path = "mytool cache path"
clean = "mytool cache gc"
kind = "prune"
os = "darwin"
```

`tool` is the command that must be available.
`path` is a command that prints the cache's path,
or a fixed path that starts with `/` or `~/`.
Plonge uses the last line that the command prints.
If the tool prints a label before the path, set `path_label`:
with `path_label = "global-packages"`, Plonge uses the text after
`global-packages: ` on the last line that contains it,
so a line such as `info : global-packages: /path/` gives `/path/`.
Plonge skips the rule when no line has the label,
when a line has the label but no path,
or when two lines with the label give different paths.
A `delete_contents` rule can also use `path_label`;
the labeled path gets the same checks as any other path.
If the command prints a JSON object instead,
set `path_field` to the name of the string field that holds the path,
such as `path_field = "npmCache"` for `deno info --json`.
Both `path` and `clean` commands must start with `tool`.
Command strings are split at whitespace.
Shell quoting, pipes, and variable expansion are not supported.
`os` limits a rule to one operating system,
by its Go name, such as `darwin` or `linux`.

When the `path` command prints a ZON struct, as `zig env` does,
`path_zon_field` names the top-level field that holds the path:

```toml
path = "zig env"
path_zon_field = "global_cache_dir"
```

A relative path in that field is relative to the home directory,
where Plonge runs the command.
Plonge reads the whole struct before it uses the path.
It skips the rule when the output is not one complete ZON struct,
has text other than whitespace and comments after it,
has a field twice, has no such field,
or has a value that is not a nonempty string.
A rule can set only one of `path_label`, `path_field`, and `path_zon_field`,
and only with a `path` command.

A fixed `path` can give way to an environment variable
that holds the tool's directory.
`path_env` names the variable:

```toml
path = "~/.cargo"
path_env = "CARGO_HOME"
path_subdir = "registry"
```

When the variable is set and not empty, Plonge uses its value;
otherwise it uses `path`.
Plonge reads the variable from its own environment,
not from the environment that `mise exec` gives the tool.
It skips the rule when the value is not an absolute path.

When the cache is inside the directory that a rule resolves,
`path_subdir` names the cache's relative path below it.
Plonge joins it to whichever path the rule resolves:
a fixed `path`, the value of `path_env`, or the path that a `path` command prints.
In the example above, the cache is `$CARGO_HOME/registry` or `~/.cargo/registry`.
For RubyGems, which prints the directory above its cache:

```toml
path = "gem env gemdir"
path_subdir = "cache"
```

`path_subdir` must be a relative path of directory names:
it cannot start with `/`, end with `/`, or contain `.` or `..`.

Cargo's command that cleans its global cache, `cargo clean gc`, is unstable,
so the `cargo-registry` rule deletes the contents
of `registry` in the Cargo home: `$CARGO_HOME`, or `~/.cargo`.
It keeps `git`, whose checkouts are working trees that a user can edit,
and `bin`, `config.toml`, `credentials.toml`, and the records of `cargo install`.
Cargo 1.88 and later also delete unused files in these folders on their own.

A rule can name a `check`, a command that must not change anything:

```toml
[[global]]
id = "mytool"
tool = "mytool"
path = "mytool cache path"
clean = "mytool cache gc"
kind = "prune"
check = "mytool cache gc --dry-run"
refuse = 'cannot read project (?P<path>.+)$'
refuse_reason = "projects that mytool cannot read"
check_env = ["MYTOOL_LOG=info"]
```

`check` must start with `tool`.
Plonge runs it for `scan --global` and `clean --global`,
and again right before `--apply` runs the rule.
The rule is skipped when the check fails
or a line of its standard output or standard error matches `refuse`,
a regular expression.
`require` is also a regular expression;
when it is set, the rule is skipped unless exactly one line of that output
matches it.
For example, `check = "yarn --version"` with `require = '^1\.'`
limits a rule to Yarn 1.
A skipped rule does not count toward the totals.

A rule can add more checks, each with the same keys,
in `[[global.checks]]` tables after the rule.
The rule must have its own `check` first.
Plonge runs the checks in order and skips the rule at the first one
that does not pass:

```toml
[[global]]
id = "yarn-berry"
tool = "yarn"
path = "yarn config get cacheFolder"
clean = "yarn cache clean"
kind = "clear"
check = "yarn --version"
require = '^[0-9]+\.[0-9]+\.[0-9]+'
refuse = '^[01]\.[0-9]+\.[0-9]+'
refuse_reason = "yarn --version did not report Yarn 2 or later"

[[global.checks]]
check = "yarn config get enableGlobalCache"
require = '^true$'
```

A group named `path` in `refuse` limits matches to files that may still exist.
For absolute paths and `~/` paths, missing files do not count.
Permission errors and text that is not an absolute or `~/` path do count.
The group can run past the path to the end of the line:
Plonge tries the text up to each `: ` in turn, and then the whole text.
The report and the JSON (`refused`) list the files with `~`,
and the reason ends with how many there are.
`refuse_reason` is the text of that reason.
`check_env` sets variables for the check only.

`targets` is a command that prints what `clean` would remove,
as a JSON object that maps each name
to a list of `{"version": ..., "install_path": ...}` objects.
`targets` must start with `tool`.
Each object needs a nonempty `version` and an absolute `install_path`.
The rule's size is then the total of those directories, not its whole `path`.
When the `targets` command fails or prints something else,
`scan` reports the size of the whole `path` with a note,
and `clean` skips the rule.

A cache with no cleanup command can use `delete_contents` in place of `clean`:

```toml
[[global]]
id = "mytool-cache"
tool = "mytool"
path = "~/.mytool/cache"
delete_contents = true
kind = "clear"
```

Plonge then deletes what is in `path` and keeps the directory itself.
The default `zig-global-cache` rule gets its path from `zig env`.
Zig has no command that cleans this cache.
It holds build output and the packages that `zig fetch` and `zig build` download,
so later builds can be slower and must download packages again.
Before Zig 0.15, `zig env` printed JSON, so Plonge skips this rule;
replace it with a fixed `path` to use it with those versions.
The default `hex-packages` and `rebar3-hex` rules use fixed paths,
because neither Hex nor Rebar3 has a command that prints them.
They delete only the package folders,
and keep the Hex configuration and the `rebar3` that `rebar3 local install` makes.
A package cache moved by `HEX_HOME`, `MIX_XDG`, or `REBAR_CACHE_DIR`
is not covered; replace the rule with that `path` to use it.
The default `gradle-caches` rule deletes the contents of `caches`
in `$GRADLE_USER_HOME`, or in `~/.gradle` when the variable is not set.
It keeps `gradle.properties`, `init.d`, the wrapper's Gradle distributions,
and provisioned JDKs.
The default `maven-repository` rule deletes the contents of `~/.m2/repository`
and keeps `settings.xml` and the other files in `~/.m2`.
Maven has no command that prints the repository's path without a plugin,
so a repository moved by `localRepository` or `maven.repo.local`
is not covered; replace the rule with that `path` to use it.
Both rules need `java`, not `gradle` or `mvn`,
because many projects run these tools only through `gradlew` or `mvnw`.
A build that runs at the same time can fail.

A `delete_contents` rule can list `refuse_names`,
names of files or directories that hold data a download cannot restore:

```toml
refuse_names = ["maven-metadata-local.xml"]
```

Plonge skips the rule when its path holds an entry with one of these names
at any depth, and names the first one that it finds.
It also skips the rule when it cannot read a directory in the path,
which could hide one.
It checks when it lists the rule and again right before it deletes.
`mvn install` and `install:install-file` write `maven-metadata-local.xml`
for each artifact that they put in the repository,
and an artifact from `install-file` may exist nowhere else,
so `maven-repository` uses `refuse_names` and Plonge refuses that repository.
To clean it, delete the installed artifacts that you can build again,
or replace the rule without `refuse_names`.

A `delete_contents` rule can also list `keep_names`,
names of entries directly in its path that Plonge leaves in place:

```toml
keep_names = ["bundler"]
```

Plonge does not delete, measure, or check a kept entry,
so a Git repository inside it does not refuse the rule.
A kept entry also does not count as the path's own `.git` or `HEAD`,
even when Git reads it under that name, as it reads `head` as `HEAD`
on a case-insensitive volume.
Plonge does not look up `.git` or `HEAD` when a kept entry has that exact name,
even when the entry has more than one hard link.
For a kept entry with another spelling, such as `head`,
Plonge compares the entry that its lookup finds with the kept entry
by device and inode.
The found entry still counts when it is a file with more than one hard link,
or when an entry that Plonge deletes has the same device and inode,
because Git could read that other entry.
A `.git` that counts refuses the path;
a `HEAD` that counts refuses it only when the path is also a Git directory.
A name keeps only the entry with its exact spelling,
so `keep_names = ["HEAD"]` does not keep an entry named `head`.
A name matches only directly in the path:
an entry with the same name deeper down is deleted and checked as usual.
The action reads `delete contents of <path> except <names> (built in)`.

A `delete_contents` rule must have kind `clear`,
so it runs only with `clean --global --include-clear --apply`.
Plonge makes read-only entries writable first and does not follow symlinks.
It cannot have `clean` or `targets`; it can have a `check`.
`refuse_names` and `keep_names` are allowed only on a `delete_contents` rule.
The action reads `delete contents of <path> (built in)`.
Plonge skips the rule, and reports why, when the path is not absolute;
is `/`, the home directory, or a directory that contains the home directory,
compared by file identity so that a differently cased name cannot pass;
is a symlink or resolves through one to a different place;
is in a Git work tree or Git directory, or Git cannot check it,
as when the path or a directory above it has a `.git` entry that Git cannot use;
or does not exist or is not a directory.
It also skips the rule when the path holds a Git repository at any depth,
with the [same check as for project caches](#caches-that-hold-a-git-repository),
because the deletion would lose that repository's commits and uncommitted work.
It checks the path when it lists the rule and again right before it deletes.
`tool` must still be available, and a `path` command must still start with it.

The default `rubygems-cache` rule deletes the `cache` directory's contents
in the gem directory that `gem env gemdir` prints.
RubyGems keeps a copy of each `.gem` file that it installs there,
and has no command that removes the copies.
`gem cleanup` does something else: it uninstalls old gem versions,
which a project can still need, so Plonge does not run it.
After a clear, `gem pristine` downloads a missing copy.
`bundle cache` reports a missing gem file for a gem whose copy is gone;
with `--all-platforms`, it can download the gem instead.
Bundler keeps a bare clone of each gem's Git source in `cache/bundler/git`,
and a clone can hold commits that its remote no longer has,
so the rule has `keep_names = ["bundler"]` and leaves `cache/bundler` in place.
`bundle clean` removes the clones that the current bundle does not use.
Plonge still refuses the rule when a Git repository is anywhere else in the cache.
The rule reaches only the Ruby that `gem` runs from your home directory;
each Ruby version has its own gem directory.

When your rule has the same `id` as a default, it replaces all of the default,
so copy the default's `check`, `require`, `refuse`, `checks`, and `targets`
to keep them.
For `mise-tools` with `tool = "mise"` and a `clean` command,
`path` is used only when mise cannot report its installs directory.
A `delete_contents` rule always uses its own `path`, or its `path_env`.

### Temporary directory

The built-in `tmpdir` prune rule deletes stale entries
in the temporary directory on macOS and Linux.
Plonge uses the directory that `$TMPDIR` names,
or `/tmp` when `TMPDIR` is not set, and resolves symlinks in that path.
On macOS, `TMPDIR` is a directory for each user under `/var/folders`;
on Linux, `/tmp` is usually shared by all users.
Plonge skips the rule when the path is not absolute, does not exist,
is `/` or the home directory, contains the home directory,
or is in a Git repository.
It also skips the rule when it cannot list the processes,
for the [same reasons as for project caches](#caches-that-a-running-process-uses).

The rule looks at the entries directly in the directory,
both files and folders,
and at the session folders that Claude Code keeps,
as [Claude Code session folders](#claude-code-session-folders) describes.
An entry is stale when it and everything in it
last changed at least 24 hours ago.
To change that period, set `tmpdir_age_hours` in your rules file:

```toml
tmpdir_age_hours = 72
```

The value must be a positive number of hours that is at least one nanosecond
and at most 2,562,047 hours, the longest period that Plonge can represent.

For each file and folder, Plonge uses the later of its modification time
and its status change time,
because a file extracted from an archive can keep an old modification time.
Reading a file does not change either time.

The rule leaves these names alone without checking them,
because the system creates and manages them:

| Name | Why |
| --- | --- |
| `com.apple.*` | macOS frameworks, launchd, XPC services, and app sandboxes keep data for running processes in directories named for their bundle IDs. |
| `TemporaryItems` | macOS's Foundation framework stages documents that apps are saving here. |
| `.AddressBookLocks` | macOS Contacts keeps its lock files here. |
| `cryptex*` | macOS stages cryptex personalization data here. |
| `.X11-unix`, `.ICE-unix`, `.XIM-unix`, `.font-unix`, `.Test-unix` | X11 and the session manager listen on sockets in these directories, which `systemd-tmpfiles` creates at boot. |
| `.X*-lock` | The X server locks its display number with these files. |
| `systemd-private-*` | systemd gives each service with `PrivateTmp=` its own directory here. |
| `snap-private-tmp` | snapd keeps the private temporary directories of snaps here. |

On macOS, the rule also leaves alone any entry with the system flag `SF_NOUNLINK`,
which `ls -lO` shows as `sunlnk`.
System Integrity Protection sets this flag on folders
that macOS creates for its services,
such as `AudioComponentRegistrar` and `proactived`,
and refuses to rename or remove them.
The flag covers these folders whatever their names,
including names that later versions of macOS add.
They also have the `com.apple.rootless` extended attribute,
but Plonge does not read it:
on macOS 27, each entry in the temporary directory with that attribute
also had the flag.
The report counts these entries with the names above.

The rule's note counts two kinds of entries that it keeps without checks:
the recent entries, which changed within the period,
and the system-managed entries, which have the names above or,
on macOS, the `SF_NOUNLINK` flag.
It does not count other users' `claude-<n>` folders,
which it also leaves alone, as
[Claude Code session folders](#claude-code-session-folders) describes.
Plonge refuses a stale entry and lists it with the reason when it:

- is a symlink;
- is or holds a file or folder that belongs to another user,
  or whose owner Plonge cannot read;
- is or holds a folder on another file system,
  or a mount point on the same one, such as a bind mount,
  because the deletion would reach into the mounted folder.
  Plonge reads the mount points from `/proc/self/mountinfo` on Linux
  and from `getfsstat` on macOS,
  and skips the rule when it cannot read them;
- is used by a running process, by the
  [same check as for project caches](#caches-that-a-running-process-uses),
  through the resolved path or the path that `$TMPDIR` names;
- is or holds a socket, a named pipe, or a device,
  which a program can use without holding it open;
- holds a file or folder with `SF_NOUNLINK`,
  or got that flag after the listing, on macOS;
- holds a file or folder that changed within the period;
- is or holds a Git repository at any depth, with the
  [same check as for project caches](#caches-that-hold-a-git-repository),
  or holds a directory that Plonge cannot read.

```console
Refused /private/var/folders/xy/abc/T/build-123: in use by node (PID 911), which works in it
```

With `--apply`, Plonge checks each selected entry again
right before it deletes it,
and lists the processes again as `clean --apply` does for project caches.
If that list fails, Plonge deletes no more entries,
and the rule is skipped when it deleted none.
The outcome's size and action count only the entries that pass.
The size is the size of the selected entries, without the `(whole cache)` mark.

Plonge opens the temporary directory before it checks it,
and reads and deletes each entry through that open directory,
so a folder that is renamed or replaced by a symlink after the check
does not change what Plonge deletes.
The check records the device and inode of every file and folder in the entry,
and the deletion keeps a file that was replaced or added after the check,
with the folders that hold it, and reports a failure.
Before it removes each file or folder,
Plonge renames it to a random name in the same folder
and checks its device and inode under that name,
so a file that takes the original name after the check is kept.
Plonge renames a replaced file back,
or a file or folder that it cannot remove, such as a folder that gained a file,
with a rename that refuses
an existing destination,
`renameat2` with `RENAME_NOREPLACE` on Linux
and `renameatx_np` with `RENAME_EXCL` on macOS.
When another file has the name, or the file system does not support that rename,
Plonge keeps the replaced file under the random name
and reports its path in the outcome.
Plonge makes a read-only folder writable
through a handle that it opened and checked.
The Git, process, and size checks read the entry by its path,
so Plonge first makes sure that the path still names the checked entry.

The rule has these limits:

- The process check has the
  [limits described for project caches](#caches-that-a-running-process-uses).
  Without root, Plonge sees another user's process only through its command line,
  so on Linux your own entry in a shared `/tmp` can be in use by another user's process.
- A program can keep a path to use later without holding it open,
  such as an agent that waits between commands,
  or a tool that writes a temporary path to its settings.
  Plonge cannot see such a use;
  only the period protects the entry.
- A process can open an entry after the final check and before the deletion.
- A process that can write to a folder in an entry,
  and learns the random name before the removal,
  can put another file under that name.
- The rule does not ask Paseo or any other agent tool which paths it uses.
  A Claude Code session that waits for more than the period
  without holding a file open in its session folder
  can lose that folder.
- On macOS, the `com.apple.bsd.dirhelper` launchd job runs every day
  with `CLEAN_FILES_OLDER_THAN_DAYS` set to 3,
  as `/System/Library/LaunchDaemons/com.apple.bsd.dirhelper.plist` shows.
  Apple does not document what it deletes.
  If it deletes old files from this directory,
  a period of 3 days or longer selects little on macOS,
  which is why the default is 24 hours.
- On many Linux distributions, `systemd-tmpfiles` already deletes files in `/tmp`
  that have not been used for 10 days.

#### Claude Code session folders

Claude Code keeps a folder for each session
at `claude-<uid>/<project>/<session-uuid>`,
with a `scratchpad` folder and other files in it,
and does not remove these folders.
Claude Code puts `claude-<uid>` in the directory that `$CLAUDE_CODE_TMPDIR` names,
or in `/tmp` when that variable is not set, whatever `$TMPDIR` names.
On macOS, `$TMPDIR` is a folder under `/var/folders`,
so `claude-<uid>` is not in the temporary directory.

The rule reads `claude-<uid>` in the temporary directory
and in Claude Code's directory.
In Claude Code's directory, the rule reads only `claude-<uid>`
and leaves every other entry alone.
The rule resolves symlinks in the path of Claude Code's directory
and does not read it a second time when it is the temporary directory,
by device and inode, or when `$CLAUDE_CODE_TMPDIR` and `$TMPDIR`
name the same path.
When the rule cannot tell which directory Claude Code's directory is,
for example because the path does not exist or is not absolute,
it goes into no `claude-<uid>` folder, reports `claude-<uid>`
in the temporary directory as refused, and says why in its note.
When `$CLAUDE_CODE_TMPDIR` is not set,
`/tmp` must resolve to `/private/tmp` on macOS and to `/tmp` on Linux;
otherwise the rule does not read it.
Claude Code's directory must also pass the checks that the rule makes
on the temporary directory.
The rule finds both directories before it selects any entry.
It refuses an entry of either directory that is the other directory
or holds it, such as a folder in the temporary directory
that holds Claude Code's directory,
because deleting it would delete files that the rule does not select there.
It compares the entry with the other directory and each folder above it
by device and inode, not by name,
so a name in another case on a case-insensitive file system cannot pass,
and it does so for Claude Code's directory even when it does not read it.
The refusal says that the rule also reads that directory,
or that it reserves the directory for Claude Code when it does not read it.
The rule also stops at the other directory when it goes into folders,
so it never lists or deletes an entry in the other directory
from the directory that holds it,
such as a file in a scratchpad that is Claude Code's directory.
With `--apply`, it resolves Claude Code's directory again
before and after it measures each entry,
and refuses the entry when that directory changed.

The rule's action names the locations of the entries that it selects:
the temporary directory, Claude Code's `claude-<uid>` folder, or both.
Its note says that the rule also read `claude-<uid>` in that directory,
or found none there, or why it did not read the directory;
when the rule cannot read `claude-<uid>`, the report lists it as refused.
In the output of `plonge clean --global`, the action is in the Action column,
and the note follows the table:

```console
ID      Size     Kind   Action                                                                                       Status
tmpdir  1.2 GiB  prune  delete 4 stale entries in the temporary directory and in /private/tmp/claude-501 (built in)  would run
tmpdir: kept without checks: 3 changed in the last 24 hours, 12 managed by the system; also read claude-501 in /private/tmp
```

When Claude Code's directory is the temporary directory,
the rule reads it once,
and its process check matches the paths that either `$TMPDIR`
or Claude Code's directory names.
The process check also treats an entry as in use when a process uses
a path that names it in another case, when that path below the directory,
at the entry's depth, has the entry's device and inode,
because a case-insensitive file system finds one folder under several spellings.
It tries each spelling of the directory that the path is below,
its resolved path and the paths that `$TMPDIR`
or `$CLAUDE_CODE_TMPDIR` names,
because one can be inside another,
and compares them by whole path components,
because two spellings that match without case can differ in length,
as `s` and the long s (`ſ`) do.
When it cannot read the device and inode of such a folder
whose names match the entry's without case, for any reason,
it treats the entry as in use.
A process with the `under` use of a folder uses every path below it,
so when that folder is above the entry's depth,
even above the directory,
the check compares it with the entry's folder at the same depth
by the device and inode of the folders that they name through symlinks,
such as a symlink that names the directory,
or by names without case when it cannot read them.
The rule goes into `claude-<uid>` only by its name on disk,
so the paths that it checks spell that folder as the file system does.
When `$CLAUDE_CODE_TMPDIR` is not set,
the rule checks that `/tmp` resolves to `/private/tmp` or `/tmp`
even when `$TMPDIR` also names `/tmp`.
When that check fails and `$TMPDIR` names the same directory,
the rule reads the temporary directory as before,
but does not go into `claude-<uid>` there and reports it as refused.

On Linux, `/tmp` is usually the temporary directory,
so the rule reads it once.
When `$TMPDIR` names another directory,
the rule reads `claude-<uid>` in `/tmp` as on macOS.

In each directory, the rule goes into the `claude-<uid>` folder whose `<uid>` is your user ID,
when that folder is a folder that belongs to you on the same file system,
and is not a symlink, a mount point, or protected by macOS.
Otherwise, or when the rule cannot read `claude-<uid>`,
it keeps the folder and reports it as refused with the reason.
The rule never selects a whole `claude-<n>` folder, where `<n>` is a number,
in any case, such as `CLAUDE-501`, even one that belongs to you,
and leaves alone the `claude-<n>` folders of other user IDs,
without counting them in the rule's note.

In that folder, the rule selects a `<session-uuid>` folder
in each `<project>` folder.
`<session-uuid>` must be a folder whose name is a UUID in lowercase,
and each folder on the way must pass the same checks as `claude-<uid>`.
The rule reports a project folder or a scratchpad that it cannot read
as refused, with the reason.
The rule also refuses an entry when a folder on the way,
from `claude-<uid>` to the scratchpad,
holds a `.git` entry of any type or is a Git directory,
such as a bare repository,
by the same layout that the [Git check](#caches-that-hold-a-git-repository) refuses,
because the entry is then in a Git repository.
It refuses the entry when it cannot read one of the names that decide this,
for a reason other than a missing entry.
An example is a project or session folder in which a program ran `git init`.
The rule checks a session folder as any other entry,
and deletes the whole folder when it passes.
When a session folder changed within the period or is refused,
the rule checks each entry in its `scratchpad` folder instead,
and selects the stale entries that pass.
The rule leaves everything else in `claude-<uid>` alone,
including other files and folders beside the project folders.
When it deletes a whole session folder, it deletes everything in it,
including `tasks`;
when it selects scratchpad entries instead,
it leaves the other folders in the session folder, such as `tasks`, alone.
The report counts the session folders and the scratchpad entries
that changed within the period with the other recent entries.

Earlier versions of Plonge deleted a stale `claude-<uid>` folder as a whole,
with everything in it, and kept a recent one as a whole.
Now a stale `claude-<uid>` folder keeps the files and folders
that are not session folders,
and a session that changed recently, or that a process uses,
can lose the stale entries in its scratchpad.

With `--apply`, Plonge opens and checks Claude Code's directory again,
and refuses a selected entry there that is not a session folder
or a scratchpad entry in `claude-<uid>`.
It opens each folder on the way to a session folder again,
through the folder before it, and refuses the entry
when one of those folders became a symlink or fails another of these checks.
Before and after it measures the entry's size, right before the deletion,
it checks those folders for a Git repository again,
and checks that the path of each of those folders, and of the entry,
still names the folder or file that it checked,
and refuses the entry when one was replaced.
It also reads the name of the entry and of each of those folders
through the open folder that holds it,
and refuses the entry when one no longer has its exact name on disk,
as after a rename that changes only the case of `claude-<uid>`.
The check that a session folder is a folder uses the same status
that gives the device and inode that the deletion checks.
