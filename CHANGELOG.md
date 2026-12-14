# Changelog

> Reconstructed from git history on 2026-12-13.

## Unreleased

- Windows: resolve the default registry and gcloud ADC paths via
  `%USERPROFILE%` / `%APPDATA%\gcloud` (Windows has no `HOME`), so the default
  `%USERPROFILE%\.config\dallaslabs\firebase-apps.json` is found without
  `FIREBASE_APPS_FILE`.

- `anr`: replace the nonexistent `firebase crashlytics:issues:list` subprocess
  with the read-only Crashlytics REST API (`firebasecrashlytics.googleapis.com/v1alpha`,
  as used by firebase-tools' own Crashlytics tools). Stdlib-only auth via
  `GOOGLE_APPLICATION_CREDENTIALS`, `PLAY_KEY_FILE` or gcloud ADC.
- `anr`: per-app mapping via `--app <alias|package>`, `--firebase-app`, `--project`
  and the registry `$FIREBASE_APPS_FILE` shared with crashctl (`firebase_project`
  matches appctl).
- `anr`: real ANR counts (`anr_count`, `anr_users`, `anr_issues`), rates from
  Crashlytics session/user totals (`anr_rate_percent`, `anr_user_rate_percent`),
  a zero is reported rather than omitted, and an unknown rate is noted.
  Crashlytics failures are now errors with stable codes (`MISSING_CREDENTIALS`,
  `AUTH_FAILED`, `HUMAN_ACTION_REQUIRED` with the exact gcloud step,
  `UNKNOWN_APP`, `NOT_FOUND`, `CRASHLYTICS_API_ERROR`) instead of being
  silently dropped. `--days` is validated (1-90); `--local` toggles adb traces.
- Local ANR collection no longer hangs without a device (device check plus
  per-call adb timeout).
- `diag`: only adb, a device and Google credentials are required; the firebase
  CLI is informational (`UNSUPPORTED_FIREBASE_CLI`), as are `FIREBASE_PROJECT_ID`
  and the app registry.
- JSON failure envelopes are printed to stdout (were stderr), without HTML escaping.
- First test suite: hermetic pkg tests and end-to-end binary tests.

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