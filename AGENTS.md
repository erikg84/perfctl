# AGENTS.md — perfctl

Performance monitoring CLI for Android apps (Firebase Performance + adb).

## Workspace layout

Multi-module Go workspace (`go.work`, Go 1.26.3) with a `replace` directive:

```
go.work              # use ./cmd/perfctl and ./pkg/perfctl
cmd/perfctl/         # module github.com/dallaslabs/perfctl/cmd — cobra CLI
pkg/perfctl/         # module github.com/dallaslabs/perfctl/pkg — business logic, no external deps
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
- `pkg/perfctl/core.go`: envelope helpers (`MakePass`, `MakeFail`), `RunStartup`, `RunANR`, `RunTraces`, `RunSnapshot`, `RunDiag`, and all the adb/Firebase shell-out plumbing (parseAdbTiming, fetchFirebase* REST/CLI helpers, dumpsys parsers).
- New logic goes in pkg; cmd only wires flags and formats output.

## Gotchas

- Everything device- or store-facing is a subprocess: `adb` (`am start -W`, `force-stop`, `dumpsys meminfo/cpuinfo/battery/gfxinfo/netstats`, `top`, `/data/anr/`, `/proc/net/xt_qtaguid/stats`, `/proc/uptime`), `firebase` CLI, `gcloud auth print-access-token`, and `curl` for Firebase REST fallbacks. These are best-effort and degrade gracefully on emulators/permissions.
- Env vars: `FIREBASE_PROJECT_ID` (default project), `GOOGLE_APPLICATION_CREDENTIALS`, `FIREBASE_TOKEN`.
- `--project` flag overrides `FIREBASE_PROJECT_ID` everywhere.
- `--threshold` (startup ms / ANR %) makes exceeding the threshold exit 1 — that is expected behavior, not a crash.
- Exit codes: 0 success, 1 failure/threshold exceeded, 2 usage, 3 not found.
- `--json` is a persistent root flag; envelope shape is `{schema_version, verdict, result|error}` (see `MarshalJSON` / `MakePass` / `MakeFail`).