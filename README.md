# perfctl

Performance monitoring CLI for Android apps — startup time, ANR rate, custom traces via Firebase Performance, and live device snapshots via adb.

## Install

```sh
make install   # builds bin/perfctl and installs to ~/.local/bin/perfctl
```

## Setup

```sh
export FIREBASE_PROJECT_ID=my-firebase-project   # used by startup --firebase, anr, traces
export GOOGLE_APPLICATION_CREDENTIALS=/path/to/sa.json   # or:
export FIREBASE_TOKEN=$(firebase login:ci)
```

External tools: `adb` (on PATH, device connected) and, for Firebase-backed commands, the `firebase` CLI and/or `gcloud` + `curl`.

## Commands

| Command    | Description |
|------------|-------------|
| `startup`  | Measure cold-start time via `adb shell am start -W` (force-stops first); `--threshold` fails if exceeded; `--firebase` adds p50/p95 from Firebase Performance |
| `anr`      | Fetch ANR rate from Firebase Crashlytics plus local ANR traces from the device; `--threshold` / `--days` |
| `traces`   | Fetch custom trace data from Firebase Performance; `--trace <name>`, `--days` |
| `snapshot` | Collect a live snapshot from the device via adb: memory, CPU, battery, FPS, network stats, uptime |
| `diag`     | Check required tools (`firebase`, `adb`) and credentials |
| `cheatsheet` | Print a compact quick-reference card |

All commands accept `--json` for structured output.

## Examples

```sh
perfctl startup --app com.example.myapp --threshold 3000
perfctl startup --app com.example.myapp --project my-firebase-project --firebase
perfctl anr --app com.example.myapp --days 7 --threshold 1.0
perfctl traces --app com.example.myapp --trace screen_load
perfctl snapshot --app com.example.myapp
perfctl diag
```

## Exit codes

| Code | Meaning |
|------|---------|
| 0 | success / pass |
| 1 | failure / threshold exceeded |
| 2 | usage error |
| 3 | resource not found |