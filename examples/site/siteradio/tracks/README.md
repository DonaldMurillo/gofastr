# GoFastr FM Tracks

The live `https://gofastr.dev` build reads the playlist snapshot in
[`../media.go`](../media.go) and streams MP3s from [GoFastr Media](https://media.gofastr.dev/).
When the station changes, compare the ordered IDs, titles, vibes, durations and
filenames against the [manifest](https://media.gofastr.dev/radio/manifest.json).
Only the playlist belongs in this checkout. Leave `GOFASTR_RADIO_BASE_URL` unset
to use this mode.

For a custom station, register track metadata in `../tracks.go` (`Catalog()`).
The two options below also work with static exports.

## 1. GitHub Release + Server Disk Cache (Recommended for real songs)

Upload your `.mp3` files to a GitHub Release (e.g. tag `radio-v1`) so git history and the Go binary stay small, then point the server at the release base URL:

```bash
export GOFASTR_RADIO_BASE_URL="https://github.com/DonaldMurillo/gofastr/releases/download/radio-v1"
export GOFASTR_RADIO_CACHE_DIR="/var/cache/gofastr-radio"   # optional, defaults to OS temp dir
export GOFASTR_RADIO_CACHE_TTL="24h"                        # optional, 0 = cache indefinitely
# export GOFASTR_RADIO_TOKEN="ghp_..."                      # optional, sent only to the initial host
```

On the first request for `/radio/<file>.mp3`, the Go server downloads it once (deduplicated with `singleflight`, guarded by `core/netguard`, capped at 32 MiB, written atomically) and serves subsequent requests straight from disk with HTTP `206` Range seeking.

Running `site --export` with `GOFASTR_RADIO_BASE_URL` set fetches the tracks through the same cache and writes them into `dist/radio/*.mp3`.

## 2. Embedded Local Tracks (Default for local dev)

With the default site origin and `GOFASTR_RADIO_BASE_URL` unset, `examples/site` serves the embedded `.mp3` files in this directory directly at `/radio/<file>`.

Recommended encoding: 128–160 kbps MP3 (`ffmpeg -i input.wav -c:a libmp3lame -b:a 128k output.mp3`).
