# fkill

A terminal UI (Go + [Bubble Tea](https://github.com/charmbracelet/bubbletea))
for surveying and cleaning up any folder — inspired by
[npkill](https://github.com/voidcosmos/npkill). It gives an at-a-glance
overview, lets you delete safely (to the macOS Trash), group loose files into
type folders, and find duplicates.

```
█████ █   █ ███ █     █
█     █  █   █  █     █
████  ███    █  █     █
█     █  █   █  █     █
█     █   █ ███ █████ █████
        folder cleanup, npkill-style
```

## Requirements

- **macOS.** The `d` (delete) action moves files to the **macOS Trash** via the
  `trash` CLI at `/usr/bin/trash`, which ships with macOS **14.4 (Sonoma)** and
  later. On older macOS the rest of the tool still works — browsing, recursive
  folder sizing, grouping, and duplicate detection — but `d` reports that
  `trash` isn't available rather than deleting anything.
- **Go 1.25+** to build and install (see [`go.mod`](go.mod)).
- The **`du`** command (standard on macOS) is used to size folders recursively.

## Install

```sh
./install.sh
```

This runs `go install ./cmd/fkill`, placing the `fkill` binary in your Go bin
dir (already on your `PATH`). Then, from anywhere:

```sh
fkill                 # analyze the current directory
fkill ~/Downloads     # analyze any folder
fkill --stale-days 90 # flag files older than 90 days as stale
```

## What it shows

The header is a live overview of the current folder:

- **Total size** and item count
- **Type breakdown** — top categories with size and count (Images, Archives,
  Documents, Installers, …)
- Each row shows name, category, size, and **age** (stale files are highlighted)
- **Folders are sized recursively** (via `du`), so you can see which directories
  are actually large. On launch a splash is shown until the first scan (including
  sizing) completes; after that, navigation is instant — folders show `…` while
  their sizes stream in in the background.

## Keys

| Key | Action |
|-----|--------|
| `↑`/`k`, `↓`/`j` | move cursor |
| `pgup`/`pgdn`, `home`/`end` | page / jump |
| `enter`, `→`/`l` | open folder |
| `⌫`, `←`/`h` | go up a folder |
| `space` | mark / unmark |
| `a` | mark all / clear all |
| `d` | move marked (or current) item to **Trash** |
| `g` | **group** loose files into type folders |
| `u` | **undo** the last grouping in this folder |
| `f` | find **duplicate** files (recursive) |
| `s` / `S` | cycle sort key / reverse order |
| `.` | toggle hidden files |
| `r` | rescan |
| `?` | help |
| `q` | quit |

## Safety

- **Deletion goes to the macOS Trash** (`/usr/bin/trash`), so it's recoverable
  from Finder. Nothing is `rm`'d.
- **Grouping** only moves *loose, categorizable* files. Existing folders and
  unknown file types are left exactly where they are. Every grouping writes a
  hidden `.fkill-manifest-*.json` **before anything moves** (so even a crash
  mid-grouping leaves an undo record), then updates it with what actually
  happened; `u` reverses it.
- **Moves never overwrite.** Grouping and undo use an atomic no-replace rename
  (`RENAME_EXCL`), so a file that appears at a planned destination after the
  plan was made — a download landing in `Documents/`, a case-only name
  collision on the (case-insensitive by default) macOS filesystem — gets the
  next free ` (n)` name instead of being clobbered.
- All filesystem operations use Go's stdlib or pass **absolute paths as
  argument slices** to `trash` — never a shell string — so filenames with
  spaces, unicode, or a leading `-` are handled correctly.

## Customize

The single most useful knob is the extension → category table in
[`internal/scan/category.go`](internal/scan/category.go). Edit `extCategory` to
change how *your* files are grouped and summarized, then re-run `./install.sh`.

## Layout

```
cmd/fkill/        entrypoint + flags
internal/scan/    directory listing, du-based sizing, categorization
internal/dedup/   size-prefilter + streaming SHA-256 duplicate finder
internal/fsops/   Trash, grouping, manifest, undo (the mutating operations)
internal/ui/      Bubble Tea model, update loop, rendering
```

## Development

Run from a clone without installing:

```sh
go run ./cmd/fkill [path]
```

Build, vet, and test:

```sh
go build ./...
go vet ./...
go test ./...
```

The suite leans on **adversarial fixtures** — filenames with spaces, unicode,
leading dashes, embedded newlines, and zero-width characters — so a change that
reintroduces a shell-injection, undo data-loss, or frame-corruption bug fails
loudly. Coverage spans categorization and `du` sizing (`internal/scan`), the
size-prefilter duplicate finder including hard-link collapse (`internal/dedup`),
grouping/undo safety (`internal/fsops`), and TUI frame integrity across terminal
sizes (`internal/ui`).
