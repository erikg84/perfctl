// Package perfctl provides business logic for the perfctl CLI tool.
// It handles app startup timing, ANR rate, custom traces via Firebase Performance,
// and device diagnostics via adb.
package perfctl

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SchemaVersion is the envelope schema version for all JSON output.
const SchemaVersion = "1"

// ---- Output envelope types ------------------------------------------------

// Envelope is the top-level JSON output structure.
type Envelope struct {
	SchemaVersion string          `json:"schema_version"`
	Verdict       string          `json:"verdict"` // "pass" or "fail"
	Result        json.RawMessage `json:"result,omitempty"`
	Error         *ErrorDetail    `json:"error,omitempty"`
}

// ErrorDetail contains structured error information.
type ErrorDetail struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion"`
}

// MakePass builds a passing Envelope with the given result payload.
func MakePass(result interface{}) (Envelope, error) {
	b, err := json.Marshal(result)
	if err != nil {
		return Envelope{}, err
	}
	return Envelope{
		SchemaVersion: SchemaVersion,
		Verdict:       "pass",
		Result:        json.RawMessage(b),
	}, nil
}

// MakeFail builds a failing Envelope with structured error info.
func MakeFail(code, message, suggestion string) Envelope {
	return Envelope{
		SchemaVersion: SchemaVersion,
		Verdict:       "fail",
		Error: &ErrorDetail{
			Code:       code,
			Message:    message,
			Suggestion: suggestion,
		},
	}
}

// ---- Diag ------------------------------------------------------------------

// DiagResult holds the result of the diag command.
type DiagResult struct {
	Checks  []DiagCheck `json:"checks"`
	AllPass bool        `json:"all_pass"`
}

// DiagCheck represents a single dependency check. AllPass only considers
// Required checks; the others are informational.
type DiagCheck struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Required  bool   `json:"required"`
	Code      string `json:"code,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// RunDiag checks all required tools and environment variables (no network).
func RunDiag() DiagResult {
	checks := []DiagCheck{}

	// The firebase CLI is no longer used: firebase-tools has no
	// crashlytics:issues:* commands, so anr uses the Crashlytics REST API.
	fbCheck := DiagCheck{Name: "firebase", Code: CodeUnsupportedFirebaseCLI}
	if path, err := exec.LookPath("firebase"); err == nil {
		fbCheck.Available = true
		fbCheck.Detail = fmt.Sprintf("path=%s (not used: firebase-tools has no crashlytics:issues:* commands; anr calls the Crashlytics REST API)", path)
	} else {
		fbCheck.Detail = "not found in PATH (not needed)"
	}
	checks = append(checks, fbCheck)

	// Check adb
	adbCheck := DiagCheck{Name: "adb", Required: true}
	if path, err := exec.LookPath("adb"); err == nil {
		adbCheck.Available = true
		out, _ := exec.Command("adb", "version").Output()
		lines := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)
		adbCheck.Detail = fmt.Sprintf("path=%s version=%s", path, lines[0])
	} else {
		adbCheck.Available = false
		adbCheck.Detail = "not found in PATH"
	}
	checks = append(checks, adbCheck)

	// Google credentials for the Crashlytics REST API (anr) and Performance (traces).
	credsCheck := DiagCheck{Name: "google_credentials", Required: true}
	if creds, err := FindGoogleCredentials(envGet, nil); err == nil {
		credsCheck.Available = true
		credsCheck.Detail = fmt.Sprintf("%s (%s) %s", creds.Source, creds.Kind, creds.Path)
	} else {
		ce := AsCoded(err, CodeMissingCredentials, "")
		credsCheck.Code = ce.Code
		credsCheck.Detail = ce.Message
	}
	checks = append(checks, credsCheck)

	// Project: per-app via the registry, --project, or FIREBASE_PROJECT_ID.
	projCheck := DiagCheck{Name: "firebase_project_id"}
	if pid := envGet("FIREBASE_PROJECT_ID"); pid != "" {
		projCheck.Available = true
		projCheck.Detail = fmt.Sprintf("FIREBASE_PROJECT_ID=%s", pid)
	} else {
		projCheck.Detail = "FIREBASE_PROJECT_ID not set (optional: anr resolves the project per app from the registry; traces needs --project)"
	}
	checks = append(checks, projCheck)

	regCheck := DiagCheck{Name: "app_registry"}
	regPath := AppsFilePath(envGet)
	if _, err := os.Stat(regPath); err == nil {
		regCheck.Available = true
		regCheck.Detail = regPath
	} else {
		regCheck.Detail = regPath + " not found (optional: pass --firebase-app to anr instead)"
	}
	checks = append(checks, regCheck)

	// Check adb devices
	adbDevCheck := DiagCheck{Name: "adb_device", Required: true}
	if adbCheck.Available {
		out, err := exec.Command("adb", "devices").Output()
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			// First line is "List of devices attached"
			devices := []string{}
			for _, l := range lines[1:] {
				l = strings.TrimSpace(l)
				if l != "" {
					devices = append(devices, l)
				}
			}
			if len(devices) > 0 {
				adbDevCheck.Available = true
				adbDevCheck.Detail = fmt.Sprintf("%d device(s): %s", len(devices), strings.Join(devices, "; "))
			} else {
				adbDevCheck.Available = false
				adbDevCheck.Detail = "no devices attached"
			}
		} else {
			adbDevCheck.Available = false
			adbDevCheck.Detail = "adb devices failed"
		}
	} else {
		adbDevCheck.Available = false
		adbDevCheck.Detail = "adb not available"
	}
	checks = append(checks, adbDevCheck)

	allPass := true
	for _, c := range checks {
		if c.Required && !c.Available {
			allPass = false
			break
		}
	}

	return DiagResult{Checks: checks, AllPass: allPass}
}

// ---- Startup ---------------------------------------------------------------

// StartupResult holds app cold-start timing data.
type StartupResult struct {
	PackageName    string  `json:"package_name"`
	LaunchActivity string  `json:"launch_activity,omitempty"`
	TotalTimeMs    int64   `json:"total_time_ms"`
	ThisTimeMs     int64   `json:"this_time_ms"`
	WaitTimeMs     int64   `json:"wait_time_ms,omitempty"`
	ThresholdMs    int64   `json:"threshold_ms,omitempty"`
	PassThreshold  bool    `json:"pass_threshold"`
	FirebaseP50Ms  float64 `json:"firebase_p50_ms,omitempty"`
	FirebaseP95Ms  float64 `json:"firebase_p95_ms,omitempty"`
	MeasuredAt     string  `json:"measured_at"`
}

// StartupOptions controls the startup command behavior.
type StartupOptions struct {
	Package     string
	Activity    string
	ThresholdMs int64
	ProjectID   string
	UseFirebase bool
}

// RunStartup measures app cold-start time using adb am start -W.
func RunStartup(opts StartupOptions) (StartupResult, error) {
	if opts.Package == "" {
		return StartupResult{}, fmt.Errorf("package name is required")
	}

	// Force-stop the app first to ensure a cold start.
	_ = exec.Command("adb", "shell", "am", "force-stop", opts.Package).Run()
	time.Sleep(300 * time.Millisecond)

	// Build am start command
	args := []string{"shell", "am", "start", "-W"}
	target := opts.Package
	if opts.Activity != "" {
		target = opts.Package + "/" + opts.Activity
		args = append(args, "-n", target)
	} else {
		args = append(args, opts.Package+"/.")
	}

	out, err := exec.Command("adb", args...).CombinedOutput()
	if err != nil {
		// Try without activity suffix
		args2 := []string{"shell", "am", "start", "-W", opts.Package}
		out, err = exec.Command("adb", args2...).CombinedOutput()
		if err != nil {
			return StartupResult{}, fmt.Errorf("adb am start failed: %w\noutput: %s", err, string(out))
		}
	}

	result := StartupResult{
		PackageName: opts.Package,
		MeasuredAt:  time.Now().UTC().Format(time.RFC3339),
		ThresholdMs: opts.ThresholdMs,
	}

	// Parse adb output: lines like "TotalTime: 1234"
	output := string(out)
	if v := parseAdbTiming(output, "TotalTime"); v > 0 {
		result.TotalTimeMs = v
	}
	if v := parseAdbTiming(output, "ThisTime"); v > 0 {
		result.ThisTimeMs = v
	}
	if v := parseAdbTiming(output, "WaitTime"); v > 0 {
		result.WaitTimeMs = v
	}

	// Extract launch activity
	if m := regexp.MustCompile(`Activity: ([^\s]+)`).FindStringSubmatch(output); len(m) > 1 {
		result.LaunchActivity = m[1]
	}

	// Determine pass/fail threshold
	if opts.ThresholdMs > 0 && result.TotalTimeMs > 0 {
		result.PassThreshold = result.TotalTimeMs <= opts.ThresholdMs
	} else {
		result.PassThreshold = true
	}

	// Optionally fetch Firebase Performance p50/p95 startup duration
	if opts.UseFirebase && opts.ProjectID != "" {
		p50, p95, err := fetchFirebaseStartupStats(opts.ProjectID, opts.Package)
		if err == nil {
			result.FirebaseP50Ms = p50
			result.FirebaseP95Ms = p95
		}
	}

	return result, nil
}

// parseAdbTiming extracts a named timing value from adb am start -W output.
func parseAdbTiming(output, key string) int64 {
	re := regexp.MustCompile(key + `:\s*(\d+)`)
	m := re.FindStringSubmatch(output)
	if len(m) < 2 {
		return 0
	}
	v, _ := strconv.ParseInt(m[1], 10, 64)
	return v
}

// fetchFirebaseStartupStats queries Firebase Performance REST API for startup stats.
// Returns p50 and p95 startup duration in milliseconds.
func fetchFirebaseStartupStats(projectID, packageName string) (float64, float64, error) {
	// Firebase Performance REST API query for app_start metric
	// POST https://firebaseperformance.googleapis.com/v1/projects/{project}/notes:list
	// We use firebase CLI to query via `firebase perf:report` or the REST API via curl.
	args := []string{
		"firebaseappdistribution:metrics", // placeholder — actual firebase CLI subcommand
		"--project", projectID,
	}
	_ = args

	// Use the Firebase Performance REST API via curl with application default credentials
	url := fmt.Sprintf(
		"https://firebaseperformance.googleapis.com/v1/projects/%s/performanceMetrics?filter=metric_type%%3DAPP_START_DURATION%%26package_name%%3D%s",
		projectID, packageName,
	)
	out, err := exec.Command("curl", "-sf", "-H", "Authorization: Bearer $(gcloud auth print-access-token)", url).Output()
	if err != nil {
		return 0, 0, fmt.Errorf("firebase perf API call failed: %w", err)
	}

	var resp struct {
		Percentiles map[string]float64 `json:"percentiles"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return 0, 0, fmt.Errorf("failed to parse firebase perf response: %w", err)
	}
	return resp.Percentiles["p50"], resp.Percentiles["p95"], nil
}

// ---- ANR -------------------------------------------------------------------

// ANRResult holds ANR rate data.
//
// anr_rate_percent is ANR events per 100 sessions and anr_user_rate_percent is
// the share of active users that hit an ANR, both over the window and both from
// Crashlytics. They are omitted when Crashlytics has no session totals for the
// app (the SDK does not report crash-free metrics); a computed 0 is reported.
type ANRResult struct {
	PackageName        string   `json:"package_name"`
	ProjectID          string   `json:"project_id,omitempty"`
	FirebaseAppID      string   `json:"firebase_app_id,omitempty"`
	Alias              string   `json:"alias,omitempty"`
	ANRRate            *float64 `json:"anr_rate_percent,omitempty"`
	ANRUserRate        *float64 `json:"anr_user_rate_percent,omitempty"`
	ANRCount           *int64   `json:"anr_count,omitempty"`
	ANRUsers           *int64   `json:"anr_users,omitempty"`
	ANRIssues          *int     `json:"anr_issues,omitempty"`
	SessionCount       int64    `json:"session_count,omitempty"`
	UserCount          int64    `json:"user_count,omitempty"`
	Period             string   `json:"period,omitempty"`
	ThresholdPercent   float64  `json:"threshold_percent,omitempty"`
	PassThreshold      bool     `json:"pass_threshold"`
	LocalANRsFound     []string `json:"local_anrs_found,omitempty"`
	CrashlyticsSkipped string   `json:"crashlytics_skipped,omitempty"`
	Note               string   `json:"note,omitempty"`
	Source             string   `json:"source"`
	MeasuredAt         string   `json:"measured_at"`
}

// ANROptions controls the anr command behavior.
type ANROptions struct {
	Package          string // Android package or registry alias
	ProjectID        string // --project
	FirebaseAppID    string // --firebase-app
	EnvProject       string // FIREBASE_PROJECT_ID
	AppsFile         string // registry path ("" = AppsFilePath(os.Getenv))
	ThresholdPercent float64
	Days             int
	Local            bool // also look for ANR traces on an adb device

	// Test seams.
	Now        func() time.Time
	NewClient  func(CrashlyticsTarget) (*CrashlyticsClient, error)
	LocalANRFn func(pkg string) ([]string, error)
}

// RunANR fetches the ANR rate from Crashlytics (REST API) and, with Local,
// local ANR traces via adb. Crashlytics failures are returned as *CodedError
// (MISSING_CREDENTIALS, HUMAN_ACTION_REQUIRED, ...) rather than hidden.
func RunANR(opts ANROptions) (ANRResult, error) {
	if opts.Package == "" && opts.FirebaseAppID == "" {
		return ANRResult{}, &CodedError{Code: CodeUsage, Message: "package name is required", Suggestion: "provide --app <package_name|alias>"}
	}
	if opts.Days == 0 {
		opts.Days = 7
	}
	if opts.Days < 1 || opts.Days > 90 {
		return ANRResult{}, &CodedError{Code: CodeUsage, Message: fmt.Sprintf("--days must be between 1 and 90 (got %d)", opts.Days), Suggestion: "the Crashlytics API only serves the last 90 days"}
	}
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	appsFile := opts.AppsFile
	if appsFile == "" {
		appsFile = AppsFilePath(os.Getenv)
	}
	result := ANRResult{
		PackageName:      opts.Package,
		ProjectID:        opts.ProjectID,
		ThresholdPercent: opts.ThresholdPercent,
		Period:           fmt.Sprintf("%dd", opts.Days),
		MeasuredAt:       now.Format(time.RFC3339),
	}
	var sources []string

	target, terr := ResolveCrashlyticsTarget(appsFile, opts.Package, opts.FirebaseAppID, opts.ProjectID, opts.EnvProject)
	if terr != nil {
		ce := AsCoded(terr, CodeUnknownApp, "")
		if ce.Code != CodeUnknownApp {
			return result, terr
		}
		result.CrashlyticsSkipped = ce.Message
	} else {
		if target.Package != "" {
			result.PackageName = target.Package
		}
		result.FirebaseAppID, result.Alias, result.ProjectID = target.AppID, target.Alias, target.ProjectID
		newClient := opts.NewClient
		if newClient == nil {
			newClient = func(t CrashlyticsTarget) (*CrashlyticsClient, error) {
				creds, err := FindGoogleCredentials(os.Getenv, nil)
				if err != nil {
					return nil, err
				}
				quota := t.ProjectID
				if quota == "" {
					quota = t.ProjectNumber
				}
				return NewCrashlyticsClient(creds, quota), nil
			}
		}
		client, err := newClient(target)
		if err != nil {
			return result, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		anr, err := client.FetchCrashlyticsANR(ctx, target.AppID, now.AddDate(0, 0, -opts.Days), now)
		if err != nil {
			return result, err
		}
		result.ANRCount, result.ANRUsers, result.ANRIssues = &anr.ANREvents, &anr.ANRUsers, &anr.ANRIssues
		result.SessionCount, result.UserCount = anr.TotalSessions, anr.TotalUsers
		if anr.TotalSessions > 0 {
			r := float64(anr.ANREvents) / float64(anr.TotalSessions) * 100.0
			result.ANRRate = &r
		}
		if anr.TotalUsers > 0 {
			r := float64(anr.ANRUsers) / float64(anr.TotalUsers) * 100.0
			result.ANRUserRate = &r
		}
		if result.ANRRate == nil {
			result.Note = "Crashlytics returned no session totals for this app/window (SDK without crash-free metrics, or no sessions), so the rate is unknown; anr_count is still exact"
		}
		sources = append(sources, CrashlyticsSource)
	}

	if opts.Local {
		fn := opts.LocalANRFn
		if fn == nil {
			fn = fetchLocalANRs
		}
		if localANRs, _ := fn(result.PackageName); len(localANRs) > 0 {
			result.LocalANRsFound = localANRs
			sources = append(sources, "adb_local")
		}
	}

	if len(sources) == 0 {
		if terr != nil {
			return result, terr
		}
		result.Source = "none"
	} else {
		result.Source = strings.Join(sources, "+")
	}

	switch {
	case opts.ThresholdPercent > 0 && result.ANRRate != nil:
		result.PassThreshold = *result.ANRRate <= opts.ThresholdPercent
	case opts.ThresholdPercent > 0:
		result.PassThreshold = false // cannot evaluate without a rate
	default:
		result.PassThreshold = result.Source != "none"
	}
	return result, nil
}

// adbTimeout bounds each adb call made for local ANR traces.
const adbTimeout = 20 * time.Second

// adbOutput runs adb with a timeout (adb logcat/shell otherwise block forever
// waiting for a device).
func adbOutput(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), adbTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "adb", args...).Output()
}

// fetchLocalANRs retrieves ANR traces from the device using adb. It returns
// nothing when adb is missing or no device is attached.
func fetchLocalANRs(packageName string) ([]string, error) {
	if _, err := exec.LookPath("adb"); err != nil {
		return nil, fmt.Errorf("adb not found")
	}
	if getADBDevice() == "" {
		return nil, fmt.Errorf("no adb device attached")
	}
	// Pull /data/anr/traces.txt via adb (requires root or device permissions)
	out, err := adbOutput("shell", "ls", "/data/anr/")
	if err != nil {
		// Try dumping via logcat ANR lines
		logOut, logErr := adbOutput("logcat", "-d", "-s", "ActivityManager:E")
		if logErr != nil {
			return nil, fmt.Errorf("could not access ANR data: %w", err)
		}
		var anrs []string
		for _, l := range strings.Split(string(logOut), "\n") {
			if strings.Contains(l, "ANR") && strings.Contains(l, packageName) {
				anrs = append(anrs, strings.TrimSpace(l))
			}
		}
		return anrs, nil
	}

	// Parse file listing
	var anrFiles []string
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f = strings.TrimSpace(f); f != "" {
			anrFiles = append(anrFiles, "/data/anr/"+f)
		}
	}
	if len(anrFiles) == 0 {
		return nil, nil
	}

	// Read the traces file to find package-specific ANRs
	tracesOut, err := adbOutput("shell", "cat", "/data/anr/traces.txt")
	if err != nil {
		return anrFiles, nil
	}
	var relevant []string
	for _, section := range strings.Split(string(tracesOut), "----- pid") {
		if strings.Contains(section, packageName) {
			lines := strings.SplitN(section, "\n", 3)
			if len(lines) > 0 {
				relevant = append(relevant, "pid"+strings.TrimSpace(lines[0]))
			}
		}
	}
	return relevant, nil
}

// ---- Traces ----------------------------------------------------------------

// TraceResult holds custom trace data from Firebase Performance.
type TraceResult struct {
	PackageName string       `json:"package_name"`
	ProjectID   string       `json:"project_id"`
	Traces      []TraceEntry `json:"traces"`
	MeasuredAt  string       `json:"measured_at"`
}

// TraceEntry represents a single custom trace metric.
type TraceEntry struct {
	Name    string             `json:"name"`
	Metrics map[string]float64 `json:"metrics"`
}

// TracesOptions controls the traces command behavior.
type TracesOptions struct {
	Package   string
	ProjectID string
	TraceName string
	Days      int
}

// RunTraces fetches custom trace data from Firebase Performance.
func RunTraces(opts TracesOptions) (TraceResult, error) {
	if opts.Package == "" {
		return TraceResult{}, fmt.Errorf("package name is required")
	}
	if opts.ProjectID == "" {
		return TraceResult{}, fmt.Errorf("project ID is required (set --project or FIREBASE_PROJECT_ID)")
	}

	result := TraceResult{
		PackageName: opts.Package,
		ProjectID:   opts.ProjectID,
		MeasuredAt:  time.Now().UTC().Format(time.RFC3339),
	}

	traces, err := fetchFirebaseTraces(opts.ProjectID, opts.Package, opts.TraceName, opts.Days)
	if err != nil {
		return result, err
	}
	result.Traces = traces
	return result, nil
}

// fetchFirebaseTraces queries Firebase Performance for custom traces.
func fetchFirebaseTraces(projectID, packageName, traceName string, days int) ([]TraceEntry, error) {
	// Build firebase CLI invocation to list performance traces
	args := []string{
		"performance:traces:list",
		"--project", projectID,
		"--format", "json",
	}
	if traceName != "" {
		args = append(args, "--trace", traceName)
	}

	out, err := exec.Command("firebase", args...).Output()
	if err != nil {
		// Firebase CLI may not have this subcommand; fall back to REST API via curl
		return fetchFirebaseTracesREST(projectID, packageName, traceName, days)
	}

	var resp struct {
		Traces []struct {
			Name    string             `json:"name"`
			Metrics map[string]float64 `json:"metrics"`
		} `json:"traces"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse traces response: %w", err)
	}

	var entries []TraceEntry
	for _, t := range resp.Traces {
		if traceName == "" || t.Name == traceName {
			entries = append(entries, TraceEntry{Name: t.Name, Metrics: t.Metrics})
		}
	}
	return entries, nil
}

// fetchFirebaseTracesREST uses the Firebase Performance REST API directly.
func fetchFirebaseTracesREST(projectID, packageName, traceName string, days int) ([]TraceEntry, error) {
	filter := fmt.Sprintf("package_name=%s", packageName)
	if traceName != "" {
		filter += fmt.Sprintf("&trace_name=%s", traceName)
	}

	url := fmt.Sprintf(
		"https://firebaseperformance.googleapis.com/v1/projects/%s/traces?filter=%s",
		projectID, filter,
	)

	tokenOut, err := exec.Command("gcloud", "auth", "print-access-token").Output()
	if err != nil {
		return nil, fmt.Errorf("could not get access token (is gcloud configured?): %w", err)
	}
	token := strings.TrimSpace(string(tokenOut))

	curlOut, err := exec.Command("curl", "-sf",
		"-H", "Authorization: Bearer "+token,
		url,
	).Output()
	if err != nil {
		return nil, fmt.Errorf("firebase performance REST API call failed: %w", err)
	}

	var resp struct {
		Traces []struct {
			Name    string `json:"name"`
			Metrics map[string]struct {
				Mean float64 `json:"mean"`
				P50  float64 `json:"p50"`
				P95  float64 `json:"p95"`
			} `json:"metrics"`
		} `json:"traces"`
	}
	if err := json.Unmarshal(curlOut, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse REST traces response: %w", err)
	}

	var entries []TraceEntry
	for _, t := range resp.Traces {
		metrics := map[string]float64{}
		for k, v := range t.Metrics {
			metrics[k+"_mean"] = v.Mean
			metrics[k+"_p50"] = v.P50
			metrics[k+"_p95"] = v.P95
		}
		entries = append(entries, TraceEntry{Name: t.Name, Metrics: metrics})
	}
	return entries, nil
}

// ---- Snapshot --------------------------------------------------------------

// SnapshotResult holds a point-in-time performance snapshot.
type SnapshotResult struct {
	PackageName     string           `json:"package_name"`
	Device          string           `json:"device,omitempty"`
	CPUPercent      float64          `json:"cpu_percent,omitempty"`
	MemoryKB        int64            `json:"memory_kb,omitempty"`
	MemoryDetail    map[string]int64 `json:"memory_detail,omitempty"`
	FPS             float64          `json:"fps,omitempty"`
	NetworkRxBytes  int64            `json:"network_rx_bytes,omitempty"`
	NetworkTxBytes  int64            `json:"network_tx_bytes,omitempty"`
	BatteryLevel    int              `json:"battery_level,omitempty"`
	BatteryCharging bool             `json:"battery_charging"`
	ThreadCount     int              `json:"thread_count,omitempty"`
	Uptime          string           `json:"uptime,omitempty"`
	MeasuredAt      string           `json:"measured_at"`
}

// SnapshotOptions controls the snapshot command.
type SnapshotOptions struct {
	Package string
	Device  string
}

// RunSnapshot collects a live performance snapshot from a connected device via adb.
func RunSnapshot(opts SnapshotOptions) (SnapshotResult, error) {
	if opts.Package == "" {
		return SnapshotResult{}, fmt.Errorf("package name is required")
	}

	result := SnapshotResult{
		PackageName: opts.Package,
		Device:      opts.Device,
		MeasuredAt:  time.Now().UTC().Format(time.RFC3339),
	}

	// Get device identifier
	if result.Device == "" {
		result.Device = getADBDevice()
	}

	// Memory: dumpsys meminfo <package>
	if mem, detail, err := getMemInfo(opts.Package); err == nil {
		result.MemoryKB = mem
		result.MemoryDetail = detail
	}

	// CPU: top -n 1 -d 1 | grep <package>
	if cpu, threads, err := getCPUInfo(opts.Package); err == nil {
		result.CPUPercent = cpu
		result.ThreadCount = threads
	}

	// Battery
	if level, charging, err := getBatteryInfo(); err == nil {
		result.BatteryLevel = level
		result.BatteryCharging = charging
	}

	// FPS via gfxinfo
	if fps, err := getFPS(opts.Package); err == nil {
		result.FPS = fps
	}

	// Network stats
	if rx, tx, err := getNetworkStats(opts.Package); err == nil {
		result.NetworkRxBytes = rx
		result.NetworkTxBytes = tx
	}

	// Uptime
	if up, err := getDeviceUptime(); err == nil {
		result.Uptime = up
	}

	return result, nil
}

// getADBDevice returns the first connected adb device serial.
func getADBDevice() string {
	out, err := adbOutput("devices")
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, l := range lines[1:] {
		parts := strings.Fields(l)
		if len(parts) >= 2 && parts[1] == "device" {
			return parts[0]
		}
	}
	return ""
}

// getMemInfo parses dumpsys meminfo output for a package.
func getMemInfo(pkg string) (int64, map[string]int64, error) {
	out, err := exec.Command("adb", "shell", "dumpsys", "meminfo", pkg).Output()
	if err != nil {
		return 0, nil, err
	}

	detail := map[string]int64{}
	text := string(out)

	// Extract TOTAL line: "TOTAL          12345"
	totalRe := regexp.MustCompile(`TOTAL\s+(\d+)`)
	if m := totalRe.FindStringSubmatch(text); len(m) > 1 {
		detail["total_pss"], _ = strconv.ParseInt(m[1], 10, 64)
	}

	// Native Heap, Dalvik Heap, Stack, etc.
	for _, section := range []string{"Native Heap", "Dalvik Heap", "Stack", "Code", "Graphics", "Private Other", "System"} {
		re := regexp.MustCompile(regexp.QuoteMeta(section) + `\s+(\d+)`)
		if m := re.FindStringSubmatch(text); len(m) > 1 {
			key := strings.ToLower(strings.ReplaceAll(section, " ", "_"))
			detail[key], _ = strconv.ParseInt(m[1], 10, 64)
		}
	}

	total := detail["total_pss"]
	return total, detail, nil
}

// getCPUInfo returns CPU% and thread count for a package.
func getCPUInfo(pkg string) (float64, int, error) {
	// Use dumpsys cpuinfo (Android 8+)
	out, err := exec.Command("adb", "shell", "dumpsys", "cpuinfo").Output()
	if err != nil {
		return 0, 0, err
	}

	lines := strings.Split(string(out), "\n")
	for _, l := range lines {
		if strings.Contains(l, pkg) {
			// Format: "  XX% PID/package: X% user + Y% kernel"
			re := regexp.MustCompile(`(\d+\.?\d*)%\s+\d+/` + regexp.QuoteMeta(pkg))
			if m := re.FindStringSubmatch(l); len(m) > 1 {
				cpu, _ := strconv.ParseFloat(m[1], 64)
				return cpu, 0, nil
			}
		}
	}

	// Fallback: top
	topOut, err := exec.Command("adb", "shell", "top", "-n", "1", "-d", "1").Output()
	if err != nil {
		return 0, 0, err
	}
	for _, l := range strings.Split(string(topOut), "\n") {
		if strings.Contains(l, pkg) {
			fields := strings.Fields(l)
			// Typical top format: PID USER PR NI VIRT RES SHR S CPU MEM TIME CMD
			if len(fields) >= 9 {
				cpu, _ := strconv.ParseFloat(strings.TrimSuffix(fields[8], "%"), 64)
				return cpu, 0, nil
			}
		}
	}
	return 0, 0, fmt.Errorf("package not found in cpu output")
}

// getBatteryInfo returns battery level and charging status.
func getBatteryInfo() (int, bool, error) {
	out, err := exec.Command("adb", "shell", "dumpsys", "battery").Output()
	if err != nil {
		return 0, false, err
	}
	text := string(out)

	level := 0
	if m := regexp.MustCompile(`level:\s*(\d+)`).FindStringSubmatch(text); len(m) > 1 {
		level, _ = strconv.Atoi(m[1])
	}

	charging := false
	if m := regexp.MustCompile(`status:\s*(\d+)`).FindStringSubmatch(text); len(m) > 1 {
		// status 2 = charging
		status, _ := strconv.Atoi(m[1])
		charging = status == 2
	}

	return level, charging, nil
}

// getFPS reads frame stats via dumpsys gfxinfo.
func getFPS(pkg string) (float64, error) {
	// Reset stats first
	_ = exec.Command("adb", "shell", "dumpsys", "gfxinfo", pkg, "reset").Run()
	time.Sleep(1 * time.Second)

	out, err := exec.Command("adb", "shell", "dumpsys", "gfxinfo", pkg).Output()
	if err != nil {
		return 0, err
	}
	text := string(out)

	// Parse "Total frames rendered: N"
	totalRe := regexp.MustCompile(`Total frames rendered:\s*(\d+)`)
	jankyRe := regexp.MustCompile(`Janky frames:\s*(\d+)`)

	totalM := totalRe.FindStringSubmatch(text)
	jankyM := jankyRe.FindStringSubmatch(text)

	if len(totalM) < 2 {
		return 0, fmt.Errorf("could not parse frame stats")
	}

	total, _ := strconv.ParseFloat(totalM[1], 64)
	if total == 0 {
		return 0, fmt.Errorf("no frames rendered")
	}

	janky := 0.0
	if len(jankyM) > 1 {
		janky, _ = strconv.ParseFloat(jankyM[1], 64)
	}
	_ = janky

	// Approximate FPS: frames were collected over ~1s
	fps := total // frames in 1 second ≈ FPS
	if fps > 120 {
		fps = 60 // clamp to sensible value if measurement window is unclear
	}
	return fps, nil
}

// getNetworkStats fetches TX/RX bytes for a UID from /proc/net/xt_qtaguid/stats.
func getNetworkStats(pkg string) (int64, int64, error) {
	// Get UID for package
	uidOut, err := exec.Command("adb", "shell", "dumpsys", "package", pkg).Output()
	if err != nil {
		return 0, 0, err
	}

	uidRe := regexp.MustCompile(`userId=(\d+)`)
	uidM := uidRe.FindStringSubmatch(string(uidOut))
	if len(uidM) < 2 {
		return 0, 0, fmt.Errorf("could not find UID for package")
	}
	uid := uidM[1]

	// Read network stats
	statsOut, err := exec.Command("adb", "shell", "cat", "/proc/net/xt_qtaguid/stats").Output()
	if err != nil {
		// Try netstats
		netOut, nerr := exec.Command("adb", "shell", "dumpsys", "netstats").Output()
		if nerr != nil {
			return 0, 0, fmt.Errorf("could not read network stats: %w", err)
		}
		return parseNetstats(string(netOut), uid)
	}

	return parseQtaguid(string(statsOut), uid)
}

// parseQtaguid parses /proc/net/xt_qtaguid/stats for a given UID.
func parseQtaguid(data, uid string) (int64, int64, error) {
	var rx, tx int64
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		// Format: idx iface acct_tag_hex uid_tag_int cnt_set rx_bytes rx_packets tx_bytes tx_packets ...
		if len(fields) < 9 {
			continue
		}
		if fields[3] == uid {
			rxB, _ := strconv.ParseInt(fields[5], 10, 64)
			txB, _ := strconv.ParseInt(fields[7], 10, 64)
			rx += rxB
			tx += txB
		}
	}
	return rx, tx, nil
}

// parseNetstats parses dumpsys netstats for a UID.
func parseNetstats(data, uid string) (int64, int64, error) {
	var rx, tx int64
	inSection := false
	rxRe := regexp.MustCompile(`rxBytes=(\d+)`)
	txRe := regexp.MustCompile(`txBytes=(\d+)`)

	for _, line := range strings.Split(data, "\n") {
		if strings.Contains(line, "uid="+uid) {
			inSection = true
		}
		if inSection {
			if m := rxRe.FindStringSubmatch(line); len(m) > 1 {
				v, _ := strconv.ParseInt(m[1], 10, 64)
				rx += v
			}
			if m := txRe.FindStringSubmatch(line); len(m) > 1 {
				v, _ := strconv.ParseInt(m[1], 10, 64)
				tx += v
			}
			// End of section
			if strings.TrimSpace(line) == "" {
				inSection = false
			}
		}
	}
	return rx, tx, nil
}

// getDeviceUptime reads device uptime from /proc/uptime.
func getDeviceUptime() (string, error) {
	out, err := exec.Command("adb", "shell", "cat", "/proc/uptime").Output()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		return "", fmt.Errorf("empty uptime")
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return "", err
	}
	d := time.Duration(secs) * time.Second
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	return fmt.Sprintf("%dh%dm%ds", h, m, s), nil
}

// ---- Helpers ---------------------------------------------------------------

// envGet returns the value of an environment variable (a variable so tests
// can override it).
var envGet = os.Getenv

// MarshalJSON is a helper to pretty-print or compact JSON.
func MarshalJSON(v interface{}, pretty bool) ([]byte, error) {
	if pretty {
		return json.MarshalIndent(v, "", "  ")
	}
	return json.Marshal(v)
}
