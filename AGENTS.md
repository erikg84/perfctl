# AGENTS.md — perfctl

Performance monitoring CLI for Android apps (Firebase Performance + adb).

## Workspace layout

Multi-module Go workspace (`go.work`, Go 1.26.3) with a `replace` directive:

```
go.work              # use ./cmd/perfctl and ./pkg/perfctl
cmd/perfctl/         # module github.com/dallaslabs/perfctl/cmd — cobra CLI
pkg/perfctl/         # module github.com/dallaslabs/perfctl/pkg — business logic, stdlib only
```

- `cmd`'s go.mod replaces `github.com/dallaslabs/perfctl/pkg` with `../../pkg/perfctl`.
- Only external dependency in the workspace: `github.com/spf13/cobra`.

## Commands

Use the Makefile at the repo root, not raw `go` at the root:

```sh
make build    # builds bin/perfctl (from cmd/perfctl)
make install  # build + copy to ~/.local/bin/perfctl
make test     # go test in pkg/perfctl and cmd/perfctl
make tidy     # go mod tidy in both modules
make clean    # remove bin/
make help     # list targets
```

## cmd vs pkg boundaries

- `cmd/perfctl/main.go`: cobra commands (`startup`, `anr`, `traces`, `snapshot`, `diag`, `cheatsheet`), flag wiring, `printError`/`printResult` output, exit codes.
- `pkg/perfctl/core.go`: envelope helpers (`MakePass`, `MakeFail`), `RunStartup`, `RunANR`, `RunTraces`, `RunSnapshot`, `RunDiag`, and the adb/Firebase Performance plumbing (parseAdbTiming, fetchFirebase* REST/CLI helpers, dumpsys parsers).
- `pkg/perfctl/crashlytics.go`: stdlib-only Crashlytics REST client used by `anr` (credential discovery, service-account JWT / ADC refresh, shared app registry, Google error -> stable code mapping). It is a subset of crashctl's `pkg/crashctl` (erikg84/crashctl); keep env var names, the registry format and the error codes in step.
- New logic goes in pkg; cmd only wires flags and formats output.

## Gotchas

- Device-facing work is a subprocess: `adb` (`am start -W`, `force-stop`, `dumpsys meminfo/cpuinfo/battery/gfxinfo/netstats`, `top`, `/data/anr/`, `/proc/net/xt_qtaguid/stats`, `/proc/uptime`); `traces` / `startup --firebase` still use `gcloud auth print-access-token` + `curl`. Local ANR collection checks for an attached device first and bounds each adb call (`adb logcat` otherwise blocks forever with no device).
- `anr` never runs the `firebase` CLI (`crashlytics:issues:*` does not exist in firebase-tools 13+). It calls the read-only Crashlytics REST API (GET only; tests fail on any other method). `PERFCTL_CRASHLYTICS_API_BASE` overrides the origin (tests).
- Env vars: `GOOGLE_APPLICATION_CREDENTIALS`, then `PLAY_KEY_FILE`, then gcloud ADC (anr); `FIREBASE_APPS_FILE` (registry shared with crashctl); `FIREBASE_PROJECT_ID` (default project); `FIREBASE_TOKEN` (legacy, unused by anr).
- `--project` overrides the registry and `FIREBASE_PROJECT_ID`. End-user ADC calls send it as `x-goog-user-project`.
- JSON failure envelopes go to **stdout** (`printError`); human-readable errors go to stderr. JSON is rendered without HTML escaping.
- `bin/perfctl` is tracked in git; rebuild (`make build`) when committing code changes.
- `--threshold` (startup ms / ANR %) makes exceeding the threshold exit 1 — that is expected behavior, not a crash.
- Exit codes: 0 success, 1 failure/threshold exceeded, 2 usage, 3 not found.
- `--json` is a persistent root flag; envelope shape is `{schema_version, verdict, result|error}` (see `MarshalJSON` / `MakePass` / `MakeFail`).