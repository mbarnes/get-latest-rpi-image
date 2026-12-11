# get-latest-rpi-image

Downloads and extracts the latest Raspberry Pi OS Lite image, skipping the work
if the extracted image is already on disk.

## Build

```sh
go build
```

## Usage

```sh
./get-latest-rpi-image [-arch ARCH] [-dir DIR] [-keep N]
```

| Flag | Default | Description |
| --- | --- | --- |
| `-arch` | `arm64` | Architecture, as used in the download URL (`arm64`, `armhf`, …) |
| `-dir` | current directory | Where image files are stored and saved |
| `-keep` | omitted — keep all | After a successful download, keep only the `N` newest images (`N` ≥ 1) |

## What it does

1. Lists `https://downloads.raspberrypi.org/raspios_lite_${arch}/images/` and
   picks the newest `raspios_lite_${arch}-YYYY-MM-DD/` release directory.
2. Finds the `*-lite.img.xz` archive in that directory.
3. If the corresponding `*-lite.img` already exists in `-dir`, exits silently
   without downloading anything.
4. Otherwise downloads the archive, resuming a partial file if one is present.
5. Verifies the download against the published `.sha256` file. On a mismatch the
   archive is deleted so that a re-run starts clean, and the program exits
   non-zero.
6. Decompresses the archive to `*-lite.img` and removes the archive.
7. If `-keep N` was given, deletes all but the `N` newest images.

## Pruning with `-keep`

Omit `-keep` to keep every image. When given, `N` must be 1 or more; `-keep 0`
is rejected rather than treated as a second way to spell "keep all".

`-keep N` runs only as the last step of a successful download, so:

* a failed download (bad checksum, network error, unreachable mirror) never
  deletes anything;
* a run that finds the latest image already on disk never deletes anything.

"Newest" means the release date in the file name (`2026-12-11-raspios-…`), not
the file's modification time, so copying or re-downloading an image does not
change which ones are kept.

Only files matching this tool's own naming scheme *for the selected
architecture* are candidates. Images for other architectures and any unrelated
files in the directory are left alone, so running with `-arch arm64 -keep 3`
and `-arch armhf -keep 3` in the same directory keeps three of each rather than
having the two runs delete each other's images.

## Output

The program is quiet by default so it can be run from cron without generating
mail on every run:

* a run with nothing to do prints nothing and exits 0;
* a run that downloads or prunes reports what it did on stdout;
* errors go to stderr and the program exits non-zero.

The byte-by-byte progress indicator is written to stderr only when stderr is a
terminal, so it never appears in a cron job's output.

```crontab
17 4 * * *  /usr/local/bin/get-latest-rpi-image -dir /srv/images -keep 3
```

## Implementation notes

Decompression uses a pure-Go xz decoder, so no `xz` binary is required.

The extracted image is written to a `.partial` file and renamed only on success,
so an interrupted run never leaves a truncated image that step 3 would mistake
for a complete one.
