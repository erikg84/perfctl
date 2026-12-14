# perfctl

Performance monitoring CLI for Android apps — startup time, ANR rate, custom traces via Firebase Performance, and live device snapshots via adb.

## Install

```sh
make install   # builds bin/perfctl and installs to ~/.local/bin/perfctl
```

## Setup

```sh
# anr: Crashlytics REST API credentials, first match wins
export GOOGLE_APPLICATION_CREDENTIALS=/path/to/sa.json   # Firebase Crashlytics Viewer role
export PLAY_KEY_FILE=/path/to/sa.json                    # appctl's name for the same SA
gcloud auth application-default login                    # user ADC fallback

# per-app mapping shared with crashctl (alias -> Firebase app + project)
export FIREBASE_APPS_FILE=~/.config/dallaslabs/firebase-apps.json

export FIREBASE_PROJECT_ID=my-firebase-project   # default project for startup --firebase / traces
```

External tools: `adb` (on PATH, device connected) for startup/snapshot and local ANR
traces; `gcloud` + `curl` for `traces` / `startup --firebase`. The `firebase` CLI is
**not** used (firebase-tools has no `crashlytics:issues:*` commands).

### App registry (`anr`)

`perfctl anr --app` takes a package name or an alias. The Firebase App ID comes from
`--firebase-app` or from the registry `$FIREBASE_APPS_FILE` (default
`~/.config/dallaslabs/firebase-apps.json`; on Windows
`%USERPROFILE%\.config\dallaslabs\firebase-apps.json`, because Windows does not set
`HOME`). crashctl reads the same file. gcloud ADC is read from `~/.config/gcloud`, or
from `%APPDATA%\gcloud` on Windows:

```json
{"apps": {"overheadview": {
  "firebase_project": "overhead-499219",
  "android_package": "org.dallaslabs.overhead",
  "firebase_app_id_android": "1:<num>:android:<id>"}}}
```

`firebase_app_id_android` is `mobilesdk_app_id` in `google-services.json`.
`firebase_project` matches appctl's per-app `firebase_project`. The project is
resolved in this order: `--project`, then the registry, then `FIREBASE_PROJECT_ID`.

## Commands

| Command    | Description |
|------------|-------------|
| `startup`  | Measure cold-start time via `adb shell am start -W` (force-stops first); `--threshold` fails if exceeded; `--firebase` adds p50/p95 from Firebase Performance |
| `anr`      | ANR count and rate from the read-only Crashlytics REST API (`firebasecrashlytics.googleapis.com/v1alpha`) plus local ANR traces via adb (`--local`, default on); `--threshold` / `--days` (1-90) / `--firebase-app` / `--project` |
| `traces`   | Fetch custom trace data from Firebase Performance; `--trace <name>`, `--days` |
| `snapshot` | Collect a live snapshot from the device via adb: memory, CPU, battery, FPS, network stats, uptime |
| `diag`     | Check `adb`, a device and Google credentials (required); firebase CLI (`UNSUPPORTED_FIREBASE_CLI`), `FIREBASE_PROJECT_ID` and the app registry are informational |
| `cheatsheet` | Print a compact quick-reference card |

All commands accept `--json` for structured output.

## Examples

```sh
perfctl startup --app com.example.myapp --threshold 3000
perfctl startup --app com.example.myapp --project my-firebase-project --firebase
perfctl anr --app overheadview --days 30 --json
perfctl anr --app com.example.myapp --firebase-app 1:123:android:abc --threshold 1.0 --local=false
perfctl traces --app com.example.myapp --trace screen_load
perfctl snapshot --app com.example.myapp
perfctl diag
```

## `anr` result and error codes

- `anr_count` / `anr_users` / `anr_issues`: ANR events, impacted users and ANR
  issues over the window. A real zero is reported, not omitted.
- `anr_rate_percent`: ANR events per 100 sessions. `anr_user_rate_percent`:
  percentage of active users who hit an ANR. Both are computed from Crashlytics'
  app-wide `totalSessionsCount` / `totalUsersCount`. They are omitted, with a
  `note`, when Crashlytics has no totals for the app (SDK without crash-free
  metrics). `--threshold` compares against `anr_rate_percent` and fails when the
  rate is unknown.
- `source`: `crashlytics_rest_v1alpha`, `adb_local`, or both joined with `+`.

Failures use the v1 envelope on stdout (`--json`):

| Code | Exit | Meaning |
|------|------|---------|
| `MISSING_ARG` | 2 | missing `--app`, `--days` outside 1-90, bad `--firebase-app`, invalid registry |
| `UNKNOWN_APP` | 3 | no Firebase App ID for `--app` (not in the registry, no `--firebase-app`) and no local ANRs |
| `MISSING_CREDENTIALS` | 1 | no Google credentials |
| `AUTH_FAILED` | 1 | credentials rejected |
| `HUMAN_ACTION_REQUIRED` | 1 | grant `roles/firebasecrashlytics.viewer` or enable `firebasecrashlytics.googleapis.com`; the suggestion carries the exact `gcloud` command |
| `NOT_FOUND` | 3 | API 404 for the app |
| `CRASHLYTICS_API_ERROR` | 1 | other API failures |

## Exit codes

| Code | Meaning |
|------|---------|
| 0 | success / pass |
| 1 | failure / threshold exceeded |
| 2 | usage error |
| 3 | resource not found |