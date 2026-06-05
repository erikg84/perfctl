// perfctl — Performance monitoring CLI for Android apps via Firebase Performance and adb.
//
// Commands: startup, anr, traces, snapshot, diag, cheatsheet
// All commands support --json for machine-readable output.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	perfctl "github.com/dallaslabs/perfctl/pkg"
	"github.com/spf13/cobra"
)

// Exit codes
const (
	ExitSuccess  = 0
	ExitFail     = 1
	ExitUsage    = 2
	ExitNotFound = 3
)

// globalFlags are shared across all commands.
var globalFlags struct {
	JSON bool
}

func main() {
	root := buildRoot()
	if err := root.Execute(); err != nil {
		os.Exit(ExitUsage)
	}
}

// buildRoot constructs the Cobra command tree.
func buildRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "perfctl",
		Short: "Performance monitoring for Android apps via Firebase and adb",
		Long: `perfctl — monitor app startup time, ANR rate, custom traces via Firebase Performance,
and collect live device snapshots via adb.

Environment variables:
  FIREBASE_PROJECT_ID              Firebase project ID (used by startup, anr, traces)
  GOOGLE_APPLICATION_CREDENTIALS  Path to service account JSON
  FIREBASE_TOKEN                   Firebase CI token (alternative to service account)

Exit codes:
  0  success / pass
  1  failure / threshold exceeded
  2  usage error
  3  resource not found`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().BoolVar(&globalFlags.JSON, "json", false, "Output structured JSON")

	root.AddCommand(
		buildStartup(),
		buildANR(),
		buildTraces(),
		buildSnapshot(),
		buildDiag(),
		buildCheatsheet(),
	)

	return root
}

// ---- startup ---------------------------------------------------------------

func buildStartup() *cobra.Command {
	var flags struct {
		Package     string
		Activity    string
		ThresholdMs int64
		Project     string
		Firebase    bool
	}

	cmd := &cobra.Command{
		Use:   "startup",
		Short: "Measure app cold-start time via adb am start -W",
		Long: `Measure cold-start time for an Android app using 'adb am start -W'.
The app is force-stopped before launching to ensure a cold start.

Optionally fetches Firebase Performance p50/p95 startup duration.

Examples:
  perfctl startup --app com.example.myapp
  perfctl startup --app com.example.myapp --threshold 3000 --json
  perfctl startup --app com.example.myapp --project my-firebase-project --firebase`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if flags.Package == "" {
				printError(globalFlags.JSON, "MISSING_ARG", "--app flag is required", "provide --app <package_name>", ExitUsage)
				return nil
			}

			project := flags.Project
			if project == "" {
				project = os.Getenv("FIREBASE_PROJECT_ID")
			}

			opts := perfctl.StartupOptions{
				Package:     flags.Package,
				Activity:    flags.Activity,
				ThresholdMs: flags.ThresholdMs,
				ProjectID:   project,
				UseFirebase: flags.Firebase,
			}

			result, err := perfctl.RunStartup(opts)
			if err != nil {
				code := "STARTUP_FAILED"
				suggestion := "ensure a device is connected (adb devices) and the package is installed"
				if strings.Contains(err.Error(), "not found") {
					printError(globalFlags.JSON, code, err.Error(), suggestion, ExitNotFound)
					return nil
				}
				printError(globalFlags.JSON, code, err.Error(), suggestion, ExitFail)
				return nil
			}

			env, err := perfctl.MakePass(result)
			if err != nil {
				printError(globalFlags.JSON, "MARSHAL_ERROR", err.Error(), "", ExitFail)
				return nil
			}

			// Override verdict if threshold exceeded
			if flags.ThresholdMs > 0 && !result.PassThreshold {
				env.Verdict = "fail"
			}

			exitCode := ExitSuccess
			if env.Verdict == "fail" {
				exitCode = ExitFail
			}

			printEnvelope(globalFlags.JSON, env, result)
			os.Exit(exitCode)
			return nil
		},
	}

	cmd.Flags().StringVar(&flags.Package, "app", "", "Android package name (required)")
	cmd.Flags().StringVar(&flags.Activity, "activity", "", "Launch activity (optional, e.g. .MainActivity)")
	cmd.Flags().Int64Var(&flags.ThresholdMs, "threshold", 0, "Fail if cold-start exceeds this value in ms")
	cmd.Flags().StringVar(&flags.Project, "project", "", "Firebase project ID (overrides FIREBASE_PROJECT_ID)")
	cmd.Flags().BoolVar(&flags.Firebase, "firebase", false, "Also fetch Firebase Performance p50/p95 startup stats")

	return cmd
}

// ---- anr -------------------------------------------------------------------

func buildANR() *cobra.Command {
	var flags struct {
		Package   string
		Project   string
		Threshold float64
		Days      int
	}

	cmd := &cobra.Command{
		Use:   "anr",
		Short: "Fetch ANR rate from Firebase Crashlytics and local adb traces",
		Long: `Fetch ANR (Application Not Responding) rate for an Android app.

Data sources:
  1. Firebase Crashlytics (requires --project or FIREBASE_PROJECT_ID)
  2. Local device traces via adb (fallback)

Examples:
  perfctl anr --app com.example.myapp
  perfctl anr --app com.example.myapp --project my-project --threshold 0.5 --json
  perfctl anr --app com.example.myapp --days 30`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if flags.Package == "" {
				printError(globalFlags.JSON, "MISSING_ARG", "--app flag is required", "provide --app <package_name>", ExitUsage)
				return nil
			}

			project := flags.Project
			if project == "" {
				project = os.Getenv("FIREBASE_PROJECT_ID")
			}

			opts := perfctl.ANROptions{
				Package:          flags.Package,
				ProjectID:        project,
				ThresholdPercent: flags.Threshold,
				Days:             flags.Days,
			}

			result, err := perfctl.RunANR(opts)
			if err != nil {
				printError(globalFlags.JSON, "ANR_FAILED", err.Error(),
					"ensure Firebase credentials are configured and a device is connected", ExitFail)
				return nil
			}

			env, err := perfctl.MakePass(result)
			if err != nil {
				printError(globalFlags.JSON, "MARSHAL_ERROR", err.Error(), "", ExitFail)
				return nil
			}

			if flags.Threshold > 0 && !result.PassThreshold {
				env.Verdict = "fail"
			}

			exitCode := ExitSuccess
			if env.Verdict == "fail" {
				exitCode = ExitFail
			}

			printEnvelope(globalFlags.JSON, env, result)
			os.Exit(exitCode)
			return nil
		},
	}

	cmd.Flags().StringVar(&flags.Package, "app", "", "Android package name (required)")
	cmd.Flags().StringVar(&flags.Project, "project", "", "Firebase project ID (overrides FIREBASE_PROJECT_ID)")
	cmd.Flags().Float64Var(&flags.Threshold, "threshold", 0, "Fail if ANR rate % exceeds this value")
	cmd.Flags().IntVar(&flags.Days, "days", 7, "Number of days to look back (default 7)")

	return cmd
}

// ---- traces ----------------------------------------------------------------

func buildTraces() *cobra.Command {
	var flags struct {
		Package   string
		Project   string
		TraceName string
		Days      int
	}

	cmd := &cobra.Command{
		Use:   "traces",
		Short: "Fetch custom trace data from Firebase Performance",
		Long: `Fetch custom trace metrics from Firebase Performance Monitoring.

Requires a Firebase project ID (--project or FIREBASE_PROJECT_ID env var) and
valid credentials (GOOGLE_APPLICATION_CREDENTIALS or FIREBASE_TOKEN).

Examples:
  perfctl traces --app com.example.myapp --project my-project
  perfctl traces --app com.example.myapp --project my-project --trace checkout_flow --json
  perfctl traces --app com.example.myapp --project my-project --days 14`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if flags.Package == "" {
				printError(globalFlags.JSON, "MISSING_ARG", "--app flag is required", "provide --app <package_name>", ExitUsage)
				return nil
			}

			project := flags.Project
			if project == "" {
				project = os.Getenv("FIREBASE_PROJECT_ID")
			}

			opts := perfctl.TracesOptions{
				Package:   flags.Package,
				ProjectID: project,
				TraceName: flags.TraceName,
				Days:      flags.Days,
			}

			result, err := perfctl.RunTraces(opts)
			if err != nil {
				code := "TRACES_FAILED"
				suggestion := "ensure GOOGLE_APPLICATION_CREDENTIALS or FIREBASE_TOKEN is set and --project is provided"
				if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "404") {
					printError(globalFlags.JSON, code, err.Error(), suggestion, ExitNotFound)
					return nil
				}
				printError(globalFlags.JSON, code, err.Error(), suggestion, ExitFail)
				return nil
			}

			env, err := perfctl.MakePass(result)
			if err != nil {
				printError(globalFlags.JSON, "MARSHAL_ERROR", err.Error(), "", ExitFail)
				return nil
			}

			printEnvelope(globalFlags.JSON, env, result)
			os.Exit(ExitSuccess)
			return nil
		},
	}

	cmd.Flags().StringVar(&flags.Package, "app", "", "Android package name (required)")
	cmd.Flags().StringVar(&flags.Project, "project", "", "Firebase project ID (overrides FIREBASE_PROJECT_ID)")
	cmd.Flags().StringVar(&flags.TraceName, "trace", "", "Filter to a specific trace name")
	cmd.Flags().IntVar(&flags.Days, "days", 7, "Number of days to look back (default 7)")

	return cmd
}

// ---- snapshot --------------------------------------------------------------

func buildSnapshot() *cobra.Command {
	var flags struct {
		Package string
		Device  string
	}

	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "Collect live performance snapshot from device via adb",
		Long: `Collect a live performance snapshot from a connected Android device.

Collects: CPU%, memory (PSS), FPS (via gfxinfo), network TX/RX bytes,
battery level, thread count, and device uptime.

Examples:
  perfctl snapshot --app com.example.myapp
  perfctl snapshot --app com.example.myapp --json
  perfctl snapshot --app com.example.myapp --device emulator-5554`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if flags.Package == "" {
				printError(globalFlags.JSON, "MISSING_ARG", "--app flag is required", "provide --app <package_name>", ExitUsage)
				return nil
			}

			opts := perfctl.SnapshotOptions{
				Package: flags.Package,
				Device:  flags.Device,
			}

			result, err := perfctl.RunSnapshot(opts)
			if err != nil {
				printError(globalFlags.JSON, "SNAPSHOT_FAILED", err.Error(),
					"ensure a device is connected (adb devices) and the package is running", ExitFail)
				return nil
			}

			env, err := perfctl.MakePass(result)
			if err != nil {
				printError(globalFlags.JSON, "MARSHAL_ERROR", err.Error(), "", ExitFail)
				return nil
			}

			printEnvelope(globalFlags.JSON, env, result)
			os.Exit(ExitSuccess)
			return nil
		},
	}

	cmd.Flags().StringVar(&flags.Package, "app", "", "Android package name (required)")
	cmd.Flags().StringVar(&flags.Device, "device", "", "ADB device serial (default: first connected device)")

	return cmd
}

// ---- diag ------------------------------------------------------------------

func buildDiag() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "diag",
		Short: "Check all required tools and credentials",
		Long: `Check availability of all required tools (firebase, adb) and environment variables.

Checks performed:
  - firebase CLI availability and version
  - adb availability and version
  - GOOGLE_APPLICATION_CREDENTIALS or FIREBASE_TOKEN environment variable
  - FIREBASE_PROJECT_ID environment variable
  - Connected adb devices

Examples:
  perfctl diag
  perfctl diag --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			result := perfctl.RunDiag()

			env, err := perfctl.MakePass(result)
			if err != nil {
				printError(globalFlags.JSON, "MARSHAL_ERROR", err.Error(), "", ExitFail)
				return nil
			}

			if !result.AllPass {
				env.Verdict = "fail"
			}

			exitCode := ExitSuccess
			if !result.AllPass {
				exitCode = ExitFail
			}

			if globalFlags.JSON {
				b, _ := json.MarshalIndent(env, "", "  ")
				fmt.Println(string(b))
			} else {
				fmt.Printf("perfctl diag — %s\n\n", verdictLabel(env.Verdict))
				for _, check := range result.Checks {
					status := "OK  "
					if !check.Available {
						status = "FAIL"
					}
					fmt.Printf("  [%s] %-30s %s\n", status, check.Name, check.Detail)
				}
				fmt.Println()
				if result.AllPass {
					fmt.Println("All checks passed.")
				} else {
					fmt.Println("One or more checks failed. See details above.")
				}
			}

			os.Exit(exitCode)
			return nil
		},
	}
	return cmd
}

// ---- cheatsheet ------------------------------------------------------------

func buildCheatsheet() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cheatsheet",
		Short: "Print a compact quick-reference for perfctl",
		Long:  `Print a compact quick-reference card for the perfctl CLI.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cheatsheet := `
╔══════════════════════════════════════════════════════════════════════╗
║                    perfctl — quick reference                         ║
╠══════════════════════════════════════════════════════════════════════╣
║ STARTUP  Measure cold-start time via adb am start -W                ║
║   perfctl startup --app <pkg>                                        ║
║   perfctl startup --app <pkg> --threshold 3000 --json               ║
║   perfctl startup --app <pkg> --firebase --project <id>             ║
╠══════════════════════════════════════════════════════════════════════╣
║ ANR      Fetch ANR rate from Firebase Crashlytics + adb traces      ║
║   perfctl anr --app <pkg>                                            ║
║   perfctl anr --app <pkg> --threshold 0.5 --days 30 --json          ║
╠══════════════════════════════════════════════════════════════════════╣
║ TRACES   Fetch custom traces from Firebase Performance              ║
║   perfctl traces --app <pkg> --project <id>                         ║
║   perfctl traces --app <pkg> --project <id> --trace checkout_flow   ║
╠══════════════════════════════════════════════════════════════════════╣
║ SNAPSHOT Live device perf snapshot (CPU, mem, FPS, battery, net)   ║
║   perfctl snapshot --app <pkg>                                       ║
║   perfctl snapshot --app <pkg> --device emulator-5554 --json        ║
╠══════════════════════════════════════════════════════════════════════╣
║ DIAG     Check tools + credentials                                  ║
║   perfctl diag                                                       ║
║   perfctl diag --json                                                ║
╠══════════════════════════════════════════════════════════════════════╣
║ ENV VARS                                                             ║
║   FIREBASE_PROJECT_ID              Firebase project                 ║
║   GOOGLE_APPLICATION_CREDENTIALS  Service account JSON path        ║
║   FIREBASE_TOKEN                   CI token (alternative)           ║
╠══════════════════════════════════════════════════════════════════════╣
║ JSON ENVELOPE                                                        ║
║   {"schema_version":"1","verdict":"pass/fail","result":{...}}       ║
║   {"schema_version":"1","verdict":"fail","error":{                  ║
║     "code":"...","message":"...","suggestion":"..."}}               ║
╠══════════════════════════════════════════════════════════════════════╣
║ EXIT CODES  0=success  1=fail  2=usage  3=not-found                 ║
╠══════════════════════════════════════════════════════════════════════╣
║ HELP                                                                 ║
║   perfctl help <command>     perfctl <command> --help               ║
╚══════════════════════════════════════════════════════════════════════╝
`
			if globalFlags.JSON {
				lines := strings.Split(strings.TrimSpace(cheatsheet), "\n")
				type CheatsheetResult struct {
					Lines []string `json:"lines"`
					Raw   string   `json:"raw"`
				}
				payload := CheatsheetResult{Lines: lines, Raw: cheatsheet}
				env, _ := perfctl.MakePass(payload)
				b, _ := json.MarshalIndent(env, "", "  ")
				fmt.Println(string(b))
			} else {
				fmt.Println(cheatsheet)
			}
			os.Exit(ExitSuccess)
			return nil
		},
	}
	return cmd
}

// ---- output helpers --------------------------------------------------------

// printEnvelope prints the output in JSON or human-readable format.
func printEnvelope(useJSON bool, env perfctl.Envelope, humanResult interface{}) {
	if useJSON {
		b, _ := json.MarshalIndent(env, "", "  ")
		fmt.Println(string(b))
		return
	}
	// Human-readable: pretty-print the result struct
	b, _ := json.MarshalIndent(humanResult, "", "  ")
	fmt.Printf("[%s] %s\n", verdictLabel(env.Verdict), string(b))
}

// printError prints a structured error and exits.
func printError(useJSON bool, code, message, suggestion string, exitCode int) {
	env := perfctl.MakeFail(code, message, suggestion)
	if useJSON {
		b, _ := json.MarshalIndent(env, "", "  ")
		fmt.Fprintln(os.Stderr, string(b))
	} else {
		fmt.Fprintf(os.Stderr, "[FAIL] %s\n", message)
		if suggestion != "" {
			fmt.Fprintf(os.Stderr, "       hint: %s\n", suggestion)
		}
	}
	os.Exit(exitCode)
}

// verdictLabel returns a display string for a verdict.
func verdictLabel(verdict string) string {
	switch verdict {
	case "pass":
		return "PASS"
	case "fail":
		return "FAIL"
	default:
		return strings.ToUpper(verdict)
	}
}
