# Changelog

> Reconstructed from git history on 2026-12-13.

## 2026-06-05

### Initial release

- cobra CLI with persistent `--json` flag and JSON envelope output (pass/fail verdicts, error code/message/suggestion).
- `startup` — cold-start measurement via `adb shell am start -W` after `am force-stop`, with `--threshold` (ms) and optional Firebase Performance p50/p95 via `--firebase`.
- `anr` — ANR rate from Firebase Crashlytics plus local ANR traces (`/data/anr/`, logcat fallback), `--threshold` / `--days`.
- `traces` — custom Firebase Performance trace data with CLI-to-REST fallback, `--trace` / `--days`.
- `snapshot` — live device snapshot via adb: meminfo, CPU, battery, FPS (gfxinfo), network stats (qtaguid/netstats), uptime; `--device` serial selection.
- `diag` — verify `firebase` and `adb` availability and auth credentials.
- `cheatsheet` — compact quick-reference card.
- Exit codes: 0 success, 1 failure/threshold exceeded, 2 usage, 3 not found.
- Makefile targets `build` (bin/perfctl), `install` (~/.local/bin), `test`, `tidy`, `clean`, `help` over a two-module `go.work` (`cmd/perfctl`, `pkg/perfctl`).