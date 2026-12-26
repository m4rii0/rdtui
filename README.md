# rdtui

`rdtui` is a Go terminal UI for managing Real-Debrid torrents.

https://github.com/user-attachments/assets/f93353ef-4d17-4178-96f9-2485b558bdc0

## Status

`rdtui` is an early public release. The core torrent management and download flows are implemented, but behavior and configuration may still change between releases.

## Personal Project Disclaimer

This repository is a personal project created and maintained by me in my own capacity. It is not affiliated with, endorsed by, sponsored by, or representative of my employer or any company I work for.

All code, opinions, design decisions, and documentation in this repository are my own and do not reflect the views, policies, or interests of my employer.

## Current Functionality

- Authenticate with Real-Debrid via device auth or private API token
- Browse and manage your active torrent list
- Open a detail view for individual torrents (files, seeders, speed, progress)
- Add torrents via magnet links, remote `.torrent` URLs, or local `.torrent` file imports (including batch imports)
- Select files for torrents awaiting file selection
- Resolve ready torrents to direct download URLs and copy them to the clipboard
- Download resolved links locally using the built-in HTTP downloader or an app-managed `aria2c` session
- Monitor in-progress downloads with a live progress screen, with options to open the completed file, reveal it in its directory, or delete the source torrent
- Fuzzy search and filter torrents
- Sort torrents by status, progress, size, date, or name
- Batch operations: select multiple torrents to delete, copy URLs, or download completed torrents in bulk
- Explicit self-update: check for newer stable releases and install them from GitHub (`rdtui check-update`, `rdtui update`)
- Delete torrents
- Built-in help overlay listing all available shortcuts

## Requirements

- Go 1.27.5+; `mise install` uses the same Go toolchain as CI.
- A Real-Debrid account
- `aria2c` installed on `PATH` only if you want to use the optional `aria2` download backend

## Install

```bash
go install github.com/m4rii0/rdtui/cmd/rdtui@latest
```

Then run:

```bash
rdtui
```

### Publish a Release or Release Candidate

In GitHub, open **Actions → Release → Run workflow**, select the branch/ref to
build, and choose:

- **bump:** `patch`, `minor`, or `major` (default: `patch`).
- **channel:** `rc` or `stable` (default: `stable`).

The target version is calculated from the highest stable Git tag. For example,
with `v1.2.3` as the latest stable tag, `minor` + `rc` publishes
`v1.3.0-rc.1`; repeating it publishes `v1.3.0-rc.2`. Selecting `minor` + `stable`
publishes `v1.3.0`, ignoring the RC suffixes.

RCs are GitHub **prereleases**, never `latest`. Download their binaries manually
from the corresponding GitHub release to test them. `rdtui check-update` and
`rdtui update` continue to use stable releases only.

Both channels run verification and race tests before building the six platform
binaries, checking their embedded version, generating checksums, and attesting
the binaries and checksums with GitHub artifact attestations.
Only then does the workflow create and push the tag and publish the release.
Retrying publication for an older stable tag does not make it `latest` if a
newer stable release has already been published.
If a same-version retry finds a draft, it uploads the assets before publishing
the draft with the original release channel.
The final stable release is rebuilt, not promoted from an RC's existing assets:
select the same tested commit/ref when publishing it, and ensure the target
stable version has not advanced since testing.

Release runs are serialized across branches and channels to avoid version
collisions. GitHub may replace an older pending run with a newer dispatch; this
is not a FIFO queue. The existing `release` environment protections still apply.

### Verify Release Assets

Release binaries and checksums have signed build provenance attestations stored
in GitHub. With the GitHub CLI installed and authenticated, verify a downloaded
release from the directory containing its assets:

```bash
gh attestation verify checksums.txt \
  --repo m4rii0/rdtui \
  --cert-identity 'https://github.com/m4rii0/rdtui/.github/workflows/release.yml@refs/heads/main'

sha256sum --check checksums.txt
```

This identity is for a manual workflow dispatch from `main`. For another trusted
branch or tag, replace `refs/heads/main` with that exact dispatch ref. The signing
identity follows the ref used to run the workflow, not the release tag created
later inside the job; do not broaden the identity check to arbitrary refs.

You can also verify an individual binary directly with the same
`gh attestation verify` command, replacing `checksums.txt` with its filename.

## Build

```bash
make build
```

This compiles the binary to `bin/rdtui` and embeds the current git version via ldflags. Local builds default to `vX.Y.Z-shorthash`; dirty local builds append SemVer build metadata, for example `v1.2.3-abc1234+dirty`.

For a plain build without version info:

```bash
go build ./cmd/rdtui
```

## Run

```bash
go run ./cmd/rdtui
```

Or after building:

```bash
./bin/rdtui
```

To check the embedded version:

```bash
rdtui --version
```

To check whether a newer stable GitHub release is available:

```bash
rdtui check-update
```

To explicitly update a released binary:

```bash
rdtui update
```

Preview the update action without replacing files:

```bash
rdtui update --dry-run
```

Self-update is explicit only: normal TUI startup does not check for or install updates. The updater performs a SHA256 integrity check against `checksums.txt` before install; use the Sigstore commands above when you need release authenticity verification. Windows builds download and verify the replacement executable, then print manual replacement instructions.

On first run the app will ask you to authenticate.

## Authentication

`rdtui` supports two auth modes.

### 1. Device Auth

Recommended for normal use.

Choose device auth in the TUI, open the shown Real-Debrid verification URL, enter the user code, approve the app, then return to the terminal.

The app stores the resulting user-bound credentials locally and reuses them on later runs.

### 2. Private API Token

If you prefer, choose token auth and paste your Real-Debrid private API token.

The token field masks typed and pasted text. Debug logs omit the contents of
keypresses. The token is validated before the torrent UI is enabled.

If another process keeps `debug.log` open on Windows, the current session writes
to a separate private log and prints its path on stderr.

You can also provide it through:

```bash
RDTUI_PRIVATE_TOKEN=... go run ./cmd/rdtui
```

Credential precedence is:
1. nonempty `RDTUI_PRIVATE_TOKEN`
2. private token saved in `config.json`
3. stored device-auth credentials
4. interactive auth prompt

Invalid explicit private tokens report an error rather than falling back to device
auth. Device tokens refresh automatically before authenticated requests when
missing or within one minute of expiry. Concurrent requests share a refresh;
private tokens do not use OAuth refresh. Signing in with a device leaves a
configured private token in place. To use device credentials on the next launch,
unset `RDTUI_PRIVATE_TOKEN` and remove the saved `private_token` from `config.json`.

New device credentials (including rotated refresh tokens) must be saved before
API use. If saving fails, the app reports a persistence error and retains the new
credentials in memory to retry saving without repeating OAuth. They are **not
usable until saved**. Fix the storage problem and retry before quitting: pending
credentials are lost on exit and reauthentication may be needed. Missing stored
credentials prompt authentication; corrupt or unreadable credentials report the
underlying error instead.

## Configuration

The app stores local state in your config directory:

- Linux: `~/.config/rdtui/`
- macOS: `~/Library/Application Support/rdtui/`
- Windows: `%AppData%\rdtui\`

### `config.json`

Example:

```json
{
  "private_token": "",
  "default_download_dir": "/home/you/Downloads",
  "download_backend": "aria2",
  "aria2c_path": ""
}
```

- `private_token` is optional. If present, it is used before stored device-auth credentials.
- `default_download_dir` controls where local downloads are saved. If omitted, it defaults to `~/Downloads`.
- `download_backend` supports `aria2` or `direct`. If omitted or invalid, it defaults to `direct`.
- `aria2c_path` is optional and only used when `download_backend` is `aria2`. Leave it empty to use `aria2c` from `PATH`.
- `api_base_url` and `oauth_base_url` optionally select the endpoints that receive
  API and OAuth credentials. Use trusted HTTP(S) base URLs without credentials,
  query strings, or fragments. Environment overrides take precedence over these
  preferences; omitted endpoints use Real-Debrid.
- Older `external_command` entries are ignored by the managed download flow and will disappear the next time `rdtui` saves config.

Behavior summary:
- `download_backend = "direct"`: `rdtui` downloads the resolved URL with its built-in HTTP downloader and does not require `aria2c`.
- `download_backend = "aria2"`: `rdtui` starts its own loopback-only `aria2c` RPC session and monitors that download in the TUI.

Environment overrides (`RDTUI_PRIVATE_TOKEN`, `RDTUI_API_BASE_URL`, and
`RDTUI_OAUTH_BASE_URL`) affect runtime configuration, not unrelated preference
saves. An explicitly entered token is saved as entered. Configuration and device
credentials use atomic file replacement; a failed save preserves the previous
file. Concurrent updates are serialized within one application instance only.
Restart after changing backend or download-directory settings.

### `auth.json`

This file is created automatically when device auth succeeds.

## Usage

Once authenticated, the main screen shows a master-detail torrent workbench.

Key bindings (main view):
- `j` / `k`: move between torrents
- `Home` / `End`: first / last visible torrent; `PgUp` / `PgDn`: move one visible page
- `enter`: open torrent detail view
- `/`: search and filter torrents. Terms with letters use fuzzy matching; dates, times and numbers such as `26/12` must appear exactly. Separate terms with spaces to require all of them, for example `debian 26/12`
- `r`: refresh torrents
- `m`: add a magnet link
- `u`: add a remote `.torrent` URL
- `i`: browse the filesystem and import one or more local `.torrent` files
- `s`: select files for a torrent in `waiting_files_selection`
- `y`: resolve a ready torrent target to a direct URL and show or copy it
- `d`: resolve a ready torrent target and start a local download using the configured `download_backend`
- `x`: delete the selected torrent
- `b`: enter bulk operations mode (select multiple torrents)
- `S` / `P` / `Z` / `D` / `N`: sort by status / progress / size / date / name
- `o`: open the sort picker (selecting the current column toggles its direction)
- `a`: reopen the current download or bulk queue without starting another transfer
- `?`: toggle help overlay
- `esc`: exit bulk selection first, otherwise clear a kept filter without losing the selected torrent
- `q`: quit; confirm with `y` if a download or bulk queue is active (`enter`, `n`, or `esc` stays)

The activity strip remains visible while browsing and shows the latest download or
queue status. `a` opens it even when no torrent is selected; `esc` returns to the
previous screen. The activity shortcut is inactive in searches and text-entry forms,
where `a` remains ordinary input. Main-screen search, feedback and activity rows
reserve their space so messages do not move the table. On narrow terminals, secondary columns disappear
before the torrent name; hidden columns remain searchable and sortable.
Search highlights matching characters in displayed columns, including non-ASCII names.

Press `?` to inspect shortcuts and the full current error; use arrows or
`PgUp` / `PgDn` to scroll the help overlay. `q` also quits from detail and transfer
screens, but remains ordinary input while typing a search or editing a form.
`Ctrl+C` exits immediately without the active-work confirmation.

Bulk operations mode (`b`):
- `space`: mark/unmark torrent
- `ctrl+a`: select all, `ctrl+d`: clear selection
- `s`: select files for marked torrents awaiting file selection
- `x`: delete marked torrents
- `y`: copy URLs for marked torrents
- `d`: bulk download marked completed torrents
- `b` / `esc`: exit bulk operations mode

The selection column always reserves the same two cells, so entering or leaving
batch mode does not move columns or change which columns fit. Batch mode shows an
amber `BATCH` label and selected count beside the table title; `·` means unmarked
and `*` means marked. Its footer prioritizes marking, selecting all and exiting;
on narrow terminals `^A` is the compact label for `ctrl+a`.

Detail view (`enter`):
- `s`: select files (when applicable)
- `y`: copy URL, `d`: download, `x`: delete, `r`: refresh
- `i`: import a `.torrent` file
- `esc`: back to main view

Download progress view (`d`):
- `r`: refresh progress
- `o`: open completed file
- `s`: reveal file in directory
- `x`: delete source torrent
- `esc`: back to main view

### Managed Download

Press `d` on a ready torrent to resolve the selected target and start a managed local download. `rdtui` shows a dedicated progress screen and lets you refresh progress, open the completed file, reveal it in its directory, or delete the source torrent once the download has completed.

If target file already exists in `default_download_dir`, `rdtui` pauses first and asks whether you want to download it again, showing current local size and size difference when remote size is known.
The existing file stays available until the replacement download finishes. If a
file appears after the destination was checked and no replacement was authorized,
the download reports a conflict and leaves that file untouched.

In batch mode, press `d` after marking at least two completed torrents to create a bulk download queue. The `d` shortcut is dimmed when fewer than two marked torrents are `downloaded`. The queue defaults to the current table order, lets you reorder torrents, asks which files to download when a torrent has multiple downloadable files (single-target torrents are auto-selected), and asks for final confirmation before starting. Bulk downloads run sequentially and continue after individual failures; the summary reports completed, failed, skipped, and partial results. If a target file already exists in the download directory, you are asked whether to re-download it before that file's download starts.

In bulk operations mode, press `s` after marking torrents to select Real-Debrid source files for torrents awaiting file selection. Ineligible marked torrents are skipped instead of blocking the operation, eligible torrents are prompted one at a time in the current filtered table order, and submissions continue after individual failures.

During an active bulk download, the queue view highlights the current item and keeps it visible as the queue advances. Pressing `esc` returns to the torrent list while the queue continues in the background.

After a bulk download finishes, press `x` from the bulk summary to clean up source torrents. Only fully successful torrents are pre-selected for deletion; partial, failed, skipped, and canceled torrents remain unselected unless toggled manually. Selecting incomplete torrents triggers a warning before confirmation.

When `download_backend` is `aria2`, `rdtui` starts its own loopback-only `aria2c` RPC session for the download.

The default `direct` backend uses built-in HTTP downloads and does not require `aria2c`.

Leaving a download screen does not cancel an admitted transfer. A bulk queue
reserves download admission even while resolving URLs or awaiting overwrite;
another download cannot be inserted into it. Declining overwrite skips that item
and continues the queue. Recoverable status-query errors retain the last progress
snapshot and retry rather than starting another transfer.
If aria2 exits, the queue reports why it stopped without reclassifying files
that were already published.

On Unix, overwriting a download publishes a private file accessible to its
owner only; it does not inherit permissions or ACLs from the old destination.
If those restrictions cannot be applied, the replacement fails without
publishing the download.

Quit, termination, or terminal hangup closes admission and cancels active work,
with one shared two-second cleanup budget; cleanup errors are reported. An
ambiguous aria2 start or unconfirmed transfer stop closes download admission
conservatively: **restart the application before starting more downloads**.
Ambiguous mutations are not automatically replayed.

Shutdown stops and reaps the app-owned aria2 process directly, interrupting RPC
waits without relying on a graceful shutdown request reaching a closing socket.

If you only want the direct URL, press `y` instead. That flow still shows the URL and copies it to the clipboard when possible without starting `aria2c`.

### File Selection

For torrents in `waiting_files_selection`, the app preselects the largest file by default and lets you adjust the selection before submitting it.

### Local `.torrent` Import

The file browser only shows directories and `.torrent` files. You can select multiple `.torrent` files before importing them as a batch. Local and remote `.torrent` metadata files can be up to 16 MiB; this limit does not apply to downloaded content.
`Ctrl+A` toggles all files shown in the current directory without clearing
files selected in other directories.
While path completions are loading, Tab and Enter wait for that directory's
results instead of acting on an empty list.

Batch imports preserve partial success: successful torrents remain added, and
the app reports which files failed and why.

## Testing

```bash
make verify
make test-race
make build-all
```

`verify` checks formatting, module tidiness, vet/lint, tests, and the local build.
`build-all` cross-compiles Linux, macOS, and Windows for amd64/arm64; native
persistence tests also run in CI. For bounded, uncached local test runs, set
`GOFLAGS='-timeout=45s -count=1'` for `verify` and `test-race`.

Download polling runs every second after the previous poll completes; torrent
list refresh runs every five seconds. Batch delete/copy/file-selection requests
retain a cancelable 250-millisecond delay. See [architecture and acceptance
traceability](docs/architecture.md) for ownership, cancellation, and failure contracts.

### Record and publish the showcase

```bash
make showcase-video
```

This records the approximately 78-second offline demo and adds English captions
below the terminal. VHS records directly to MP4; no GIF is generated or converted.
The final video is 1920×1080: a native 1920×960 terminal recording with 27px text,
plus a 120px caption band with 40px text. The terminal is not upscaled.
Hidden setup builds the binary in the repository, then launches it from the
neutral `/tmp/opencode/rdtui-showcase-demo/` directory with synthetic `.torrent`
fixtures. This prevents the import browser and its path editor from exposing
your real repository path, home directory, or local directory listing. Keep the
directory change inside the hidden setup when editing the recording.
FFmpeg adds the captions and exports H.264 (`libx264`) with `yuv420p` and
`+faststart` for browser playback. The video has no audio. Recording
requires Go, VHS and its browser/`ttyd` dependencies, Python 3.9+, and FFmpeg
with the `subtitles` (libass) filter and `ffprobe`. Install Ubuntu Sans Mono for
the intended typography.

Edit `docs/assets/rdtui-showcase.tape`; each `# Caption: ...` comment starts a
caption that lasts until the next one. The renderer uses VHS screenshot frame
numbers to keep captions synchronized with screen waits and hidden setup, rather
than estimating their timing. This integration is tested with VHS 0.12.1; it
fails if VHS stops exposing the expected screenshot frame filenames. Nonzero
`LoopOffset` and non-default `PlaybackSpeed` are not supported with captions.

The final video is `bin/showcase/rdtui-showcase.mp4`, with a matching `.srt`
sidecar. All recordings, subtitles and scene screenshots stay under ignored
`bin/showcase/`: **do not commit them**. Only the tape, rendering tools, tests
and documentation belong in Git. Running VHS on the tape directly still works,
but produces a recording without captions.
To reprocess the existing recording without replaying the tour, use
`python3 scripts/showcase.py --captions-only`; this rejects a changed tape.

Test the caption renderer with `python3 -m unittest discover -s scripts/tests`.

Verify the upload format:

```bash
ffprobe -v error -select_streams v:0 \
  -show_entries stream=codec_name,pix_fmt \
  -of default=noprint_wrappers=1 bin/showcase/rdtui-showcase.mp4
```

Expected: `codec_name=h264` and `pix_fmt=yuv420p`.

Upload the video manually, rather than adding it to the repository:

1. Open an issue/PR comment editor on GitHub.
2. Drag `bin/showcase/rdtui-showcase.mp4` into the editor and wait for the upload.
3. Copy the generated GitHub attachment URL, then open the README editor. Replace
   the placeholder comment near the top with that URL on its own line and check
   the preview. The attachment uploads immediately; you do not need to post the
   issue/PR comment just to obtain its URL.
4. Save the README change only. Do not `git add` the MP4, `.srt`, or a GIF.

Generation never uploads anything or creates a commit. Re-upload the MP4 and
replace its URL when publishing an updated demo; the local `bin/` path is not a
public video link.

GitHub's [attachment limits](https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/attaching-files)
are currently 10 MB per video for free plans and 100 MB for paid plans. Check the
file size before uploading; H.264 is GitHub's recommended compatibility choice.

## License

This project is licensed under the [Apache License 2.0](LICENSE).

Copyright 2026 Mario (m4rii0).

## Legal Disclaimer

This project does not contain any copyrighted material. It is a client application that solely makes API calls to the [Real-Debrid](https://real-debrid.com) service. All content accessed through this tool is hosted and served by Real-Debrid; this repository contains no media files, torrents, or pirated content of any kind.

This project is not affiliated with, endorsed by, or connected to Real-Debrid in any way.

This software is provided "as is", without warranty of any kind, express or implied. Use it at your own risk.

## Notes

- Real-Debrid rate-limits the API, so the UI uses conservative polling.
- For multi-file torrents, Real-Debrid's file-to-link mapping can be ambiguous. The UI keeps the chosen target explicit and defaults to the safest flow available.
