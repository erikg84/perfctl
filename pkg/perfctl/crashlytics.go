package perfctl

// Crashlytics data path for `perfctl anr`.
//
// The firebase-tools `crashlytics:issues:list` command perfctl used to shell out
// to does not exist (firebase-tools 13+). ANR counts now come from the
// read-only Crashlytics REST API (firebasecrashlytics.googleapis.com/v1alpha,
// the surface firebase-tools uses for its own Crashlytics tools). This file is
// a stdlib-only subset of crashctl's client (github.com/erikg84/crashctl,
// pkg/crashctl): same credential env vars, same app registry file, same error
// codes. Keep the two in step.

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Stable error codes (shared with crashctl).
const (
	CodeMissingCredentials     = "MISSING_CREDENTIALS"
	CodeAuthFailed             = "AUTH_FAILED"
	CodeHumanActionRequired    = "HUMAN_ACTION_REQUIRED"
	CodeUnsupportedFirebaseCLI = "UNSUPPORTED_FIREBASE_CLI"
	CodeUnknownApp             = "UNKNOWN_APP"
	CodeCrashlyticsAPI         = "CRASHLYTICS_API_ERROR"
	CodeNotFound               = "NOT_FOUND"
	CodeUsage                  = "MISSING_ARG"
)

// CrashlyticsAPIBase is the default API origin+version; PERFCTL_CRASHLYTICS_API_BASE overrides it.
const CrashlyticsAPIBase = "https://firebasecrashlytics.googleapis.com/v1alpha"

// CrashlyticsSource names the data path in results.
const CrashlyticsSource = "crashlytics_rest_v1alpha"

const cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"

// CredentialEnvVars name service-account/authorized_user JSON files, in order.
// PLAY_KEY_FILE is appctl's name for the same service account.
var CredentialEnvVars = []string{"GOOGLE_APPLICATION_CREDENTIALS", "PLAY_KEY_FILE"}

// AppsFileEnv points at the app registry shared with crashctl.
const AppsFileEnv = "FIREBASE_APPS_FILE"

// CodedError carries a stable code and a concrete next step.
type CodedError struct {
	Code       string
	Message    string
	Suggestion string
}

func (e *CodedError) Error() string { return e.Code + ": " + e.Message }

// AsCoded returns err as *CodedError, wrapping unknown errors with fallback.
func AsCoded(err error, fallback, suggestion string) *CodedError {
	var ce *CodedError
	if errors.As(err, &ce) {
		return ce
	}
	return &CodedError{Code: fallback, Message: err.Error(), Suggestion: suggestion}
}

// ---- credentials -----------------------------------------------------------

// GoogleCredentials describes where tokens come from (never key material).
type GoogleCredentials struct {
	Source    string `json:"source"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Principal string `json:"principal,omitempty"`
	fetch     func(ctx context.Context) (string, error)
	tok       string
	exp       time.Time
}

// Token returns a (cached) access token.
func (c *GoogleCredentials) Token(ctx context.Context) (string, error) {
	if c.tok != "" && time.Now().Before(c.exp) {
		return c.tok, nil
	}
	t, err := c.fetch(ctx)
	if err != nil {
		return "", err
	}
	c.tok, c.exp = t, time.Now().Add(30*time.Minute)
	return t, nil
}

// StaticCredentials returns credentials that always yield tok (tests).
func StaticCredentials(tok, kind string) *GoogleCredentials {
	return &GoogleCredentials{Source: "static", Kind: kind, fetch: func(context.Context) (string, error) { return tok, nil }}
}

// FindGoogleCredentials resolves CredentialEnvVars, then gcloud ADC.
func FindGoogleCredentials(getenv func(string) string, hc *http.Client) (*GoogleCredentials, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	var problems []string
	for _, n := range CredentialEnvVars {
		if p := getenv(n); p != "" {
			c, err := loadGoogleCredentials(p, n, hc)
			if err == nil {
				return c, nil
			}
			problems = append(problems, n+": "+err.Error())
		}
	}
	if adc := adcPath(getenv, hostGOOS); adc != "" {
		if _, err := os.Stat(adc); err == nil {
			c, err := loadGoogleCredentials(adc, "adc", hc)
			if err == nil {
				return c, nil
			}
			problems = append(problems, "adc: "+err.Error())
		}
	}
	msg := "no Google credentials found (checked " + strings.Join(CredentialEnvVars, ", ") + " and gcloud application-default credentials)"
	if len(problems) > 0 {
		msg += ": " + strings.Join(problems, "; ")
	}
	return nil, &CodedError{Code: CodeMissingCredentials, Message: msg,
		Suggestion: "export GOOGLE_APPLICATION_CREDENTIALS=/path/to/service-account.json (Firebase Crashlytics Viewer role), or run `gcloud auth application-default login`"}
}

func loadGoogleCredentials(path, source string, hc *http.Client) (*GoogleCredentials, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read credentials file %s", path)
	}
	var f struct {
		Type         string `json:"type"`
		PrivateKey   string `json:"private_key"`
		ClientEmail  string `json:"client_email"`
		TokenURI     string `json:"token_uri"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("credentials file %s is not JSON", path)
	}
	c := &GoogleCredentials{Source: source, Path: path, Kind: f.Type}
	tokenURI := "https://oauth2.googleapis.com/token"
	switch f.Type {
	case "service_account":
		block, _ := pem.Decode([]byte(f.PrivateKey))
		if block == nil || f.ClientEmail == "" {
			return nil, fmt.Errorf("credentials file %s lacks a PEM private_key or client_email", path)
		}
		var key *rsa.PrivateKey
		if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			key, _ = k.(*rsa.PrivateKey)
		} else if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
			key = k
		}
		if key == nil {
			return nil, fmt.Errorf("credentials file %s: private_key cannot be parsed", path)
		}
		if f.TokenURI != "" {
			tokenURI = f.TokenURI
		}
		c.Principal = f.ClientEmail
		email := f.ClientEmail
		c.fetch = func(ctx context.Context) (string, error) {
			now := time.Now()
			hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
			cl, _ := json.Marshal(map[string]any{"iss": email, "scope": cloudPlatformScope, "aud": tokenURI, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
			unsigned := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(cl)
			sum := sha256.Sum256([]byte(unsigned))
			sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
			if err != nil {
				return "", err
			}
			return postGoogleToken(ctx, hc, tokenURI, url.Values{
				"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
				"assertion":  {unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)},
			})
		}
	case "authorized_user":
		if f.RefreshToken == "" || f.ClientID == "" {
			return nil, fmt.Errorf("credentials file %s lacks refresh_token/client_id", path)
		}
		form := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.ClientID}, "client_secret": {f.ClientSecret}, "refresh_token": {f.RefreshToken}}
		c.fetch = func(ctx context.Context) (string, error) { return postGoogleToken(ctx, hc, tokenURI, form) }
	default:
		return nil, fmt.Errorf("credentials file %s has unsupported type %q", path, f.Type)
	}
	return c, nil
}

func postGoogleToken(ctx context.Context, hc *http.Client, uri string, form url.Values) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uri, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return "", &CodedError{Code: CodeAuthFailed, Message: "token request failed: " + err.Error(), Suggestion: "check network access to oauth2.googleapis.com"}
	}
	defer resp.Body.Close()
	var tr struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Desc        string `json:"error_description"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = json.Unmarshal(body, &tr)
	if resp.StatusCode != http.StatusOK || tr.AccessToken == "" {
		return "", &CodedError{Code: CodeAuthFailed, Message: fmt.Sprintf("Google token exchange rejected the credentials (HTTP %d %s %s)", resp.StatusCode, tr.Error, tr.Desc),
			Suggestion: "the key may be revoked or the refresh token expired; create a new key or rerun `gcloud auth application-default login`"}
	}
	return tr.AccessToken, nil
}

// ---- registry --------------------------------------------------------------

// CrashlyticsTarget is a resolved Firebase app.
type CrashlyticsTarget struct {
	Alias         string `json:"alias,omitempty"`
	AppID         string `json:"firebase_app_id"`
	ProjectID     string `json:"project,omitempty"`
	ProjectNumber string `json:"project_number"`
	Package       string `json:"package,omitempty"`
}

type registryEntry struct {
	FirebaseProject      string `json:"firebase_project"`
	AndroidPackage       string `json:"android_package"`
	FirebaseAppIDAndroid string `json:"firebase_app_id_android"`
}

// AppsFilePath is $FIREBASE_APPS_FILE or ~/.config/dallaslabs/firebase-apps.json
// (%USERPROFILE%\.config\dallaslabs\firebase-apps.json on Windows).
func AppsFilePath(getenv func(string) string) string {
	return appsFilePathFor(getenv, hostGOOS)
}

func appsFilePathFor(getenv func(string) string, goos string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if p := getenv(AppsFileEnv); p != "" {
		return p
	}
	if h := homeDir(getenv, goos); h != "" {
		return filepath.Join(h, ".config", "dallaslabs", "firebase-apps.json")
	}
	return ""
}

// hostGOOS is the platform used for default-path resolution (a variable so
// tests can exercise the Windows logic on any host).
var hostGOOS = runtime.GOOS

// homeDir mirrors os.UserHomeDir through getenv: %USERPROFILE% on Windows
// (HOME as a fallback for MSYS-style shells), $HOME elsewhere. Windows does
// not set HOME.
func homeDir(getenv func(string) string, goos string) string {
	if goos == "windows" {
		if h := getenv("USERPROFILE"); h != "" {
			return h
		}
	}
	return getenv("HOME")
}

// adcPath is gcloud's application-default credentials file: $CLOUDSDK_CONFIG,
// else %APPDATA%\gcloud on Windows, else ~/.config/gcloud.
func adcPath(getenv func(string) string, goos string) string {
	dir := getenv("CLOUDSDK_CONFIG")
	switch {
	case dir != "":
	case goos == "windows" && getenv("APPDATA") != "":
		dir = filepath.Join(getenv("APPDATA"), "gcloud")
	case goos == "windows" && homeDir(getenv, goos) != "":
		dir = filepath.Join(homeDir(getenv, goos), "AppData", "Roaming", "gcloud")
	case goos != "windows" && homeDir(getenv, goos) != "":
		dir = filepath.Join(homeDir(getenv, goos), ".config", "gcloud")
	default:
		return ""
	}
	return filepath.Join(dir, "application_default_credentials.json")
}

func isFirebaseAppID(s string) bool {
	p := strings.Split(s, ":")
	return len(p) >= 4 && p[0] != "" && p[1] != "" && (p[2] == "android" || p[2] == "ios")
}

// ResolveCrashlyticsTarget maps --app (alias or package) / --firebase-app /
// --project to a Firebase Android app using the shared registry.
func ResolveCrashlyticsTarget(appsFile, app, firebaseApp, project, envProject string) (CrashlyticsTarget, error) {
	apps := map[string]registryEntry{}
	if appsFile != "" {
		raw, err := os.ReadFile(appsFile)
		if err == nil {
			var doc struct {
				Apps map[string]registryEntry `json:"apps"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				return CrashlyticsTarget{}, &CodedError{Code: CodeUsage, Message: fmt.Sprintf("app registry %s is not valid JSON: %v", appsFile, err), Suggestion: "fix the file (format: see `perfctl anr --help`)"}
			}
			if doc.Apps != nil {
				apps = doc.Apps
			}
		} else if !os.IsNotExist(err) {
			return CrashlyticsTarget{}, fmt.Errorf("read app registry %s: %w", appsFile, err)
		}
	}
	t := CrashlyticsTarget{Package: app}
	var entry *registryEntry
	for alias, e := range apps {
		ec := e
		if alias == app || strings.EqualFold(alias, app) || (e.AndroidPackage != "" && e.AndroidPackage == app) ||
			(firebaseApp != "" && e.FirebaseAppIDAndroid == firebaseApp) {
			entry, t.Alias = &ec, alias
			if ec.AndroidPackage != "" && (alias == app || strings.EqualFold(alias, app)) {
				t.Package = ec.AndroidPackage
			}
			break
		}
	}
	switch {
	case firebaseApp != "":
		if !isFirebaseAppID(firebaseApp) {
			return CrashlyticsTarget{}, &CodedError{Code: CodeUsage, Message: fmt.Sprintf("%q is not a Firebase App ID", firebaseApp), Suggestion: "pass --firebase-app 1:<project_number>:android:<id> (mobilesdk_app_id in google-services.json)"}
		}
		t.AppID = firebaseApp
	case isFirebaseAppID(app):
		t.AppID, t.Package = app, ""
	case entry != nil && entry.FirebaseAppIDAndroid != "":
		t.AppID = entry.FirebaseAppIDAndroid
	default:
		return CrashlyticsTarget{}, &CodedError{Code: CodeUnknownApp,
			Message:    fmt.Sprintf("no Firebase App ID for %q (not in %s)", app, appsFile),
			Suggestion: fmt.Sprintf(`pass --firebase-app 1:<project_number>:android:<id> (mobilesdk_app_id in google-services.json), or add {"apps":{"<alias>":{"android_package":"%s","firebase_project":"<project-id>","firebase_app_id_android":"1:..."}}} to %s`, app, appsFile)}
	}
	t.ProjectNumber = strings.Split(t.AppID, ":")[1]
	switch {
	case project != "":
		t.ProjectID = project
	case entry != nil && entry.FirebaseProject != "":
		t.ProjectID = entry.FirebaseProject
	default:
		t.ProjectID = envProject
	}
	return t, nil
}

// ---- API client ------------------------------------------------------------

// CrashlyticsClient is a read-only (GET-only) Crashlytics REST client.
type CrashlyticsClient struct {
	Base  string
	HTTP  *http.Client
	Creds *GoogleCredentials
	Quota string // x-goog-user-project for end-user credentials
}

// NewCrashlyticsClient builds a client with the default (or overridden) base.
func NewCrashlyticsClient(creds *GoogleCredentials, quota string) *CrashlyticsClient {
	base := os.Getenv("PERFCTL_CRASHLYTICS_API_BASE")
	if base == "" {
		base = CrashlyticsAPIBase
	}
	return &CrashlyticsClient{Base: strings.TrimRight(base, "/"), HTTP: &http.Client{Timeout: 30 * time.Second}, Creds: creds, Quota: quota}
}

type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	var n json.Number = json.Number(strings.Trim(string(b), `"`))
	if i, err := n.Int64(); err == nil {
		*f = flexInt(i)
	} else if fl, err := n.Float64(); err == nil {
		*f = flexInt(fl)
	}
	return nil
}

type reportMetrics struct {
	EventsCount        flexInt `json:"eventsCount"`
	ImpactedUsersCount flexInt `json:"impactedUsersCount"`
	ImpactedUsers      flexInt `json:"impactedUsers"`
	TotalUsersCount    flexInt `json:"totalUsersCount"`
	TotalSessionsCount flexInt `json:"totalSessionsCount"`
}

type issueReport struct {
	Groups []struct {
		Metrics []reportMetrics `json:"metrics"`
		Issue   *struct {
			ID        string `json:"id"`
			Title     string `json:"title"`
			ErrorType string `json:"errorType"`
		} `json:"issue"`
	} `json:"groups"`
	NextPageToken string `json:"nextPageToken"`
}

func (c *CrashlyticsClient) topIssues(ctx context.Context, appID string, start, end time.Time, errorType string, pageSize int, token string) (issueReport, error) {
	q := url.Values{}
	q.Set("filter.interval.start_time", start.UTC().Format(time.RFC3339))
	q.Set("filter.interval.end_time", end.UTC().Format(time.RFC3339))
	if errorType != "" {
		q.Set("filter.issue.error_types", errorType)
	}
	q.Set("page_size", fmt.Sprint(pageSize))
	if token != "" {
		q.Set("page_token", token)
	}
	num := strings.Split(appID, ":")[1]
	u := fmt.Sprintf("%s/projects/%s/apps/%s/reports/topIssues?%s", c.Base, num, appID, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return issueReport{}, err
	}
	tok, err := c.Creds.Token(ctx)
	if err != nil {
		return issueReport{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if c.Creds.Kind == "authorized_user" && c.Quota != "" {
		req.Header.Set("x-goog-user-project", c.Quota)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return issueReport{}, &CodedError{Code: CodeCrashlyticsAPI, Message: "Crashlytics API request failed: " + err.Error(), Suggestion: "check network access to firebasecrashlytics.googleapis.com"}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		return issueReport{}, c.mapError(resp.StatusCode, body)
	}
	var r issueReport
	if err := json.Unmarshal(body, &r); err != nil {
		return issueReport{}, &CodedError{Code: CodeCrashlyticsAPI, Message: "cannot parse Crashlytics response: " + err.Error(), Suggestion: "the v1alpha response shape may have changed"}
	}
	return r, nil
}

func (c *CrashlyticsClient) mapError(status int, body []byte) error {
	var ge struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
			Details []struct {
				Reason   string            `json:"reason"`
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &ge)
	msg := ge.Error.Message
	if msg == "" {
		msg = strings.TrimSpace(string(body))
		if len(msg) > 300 {
			msg = msg[:300]
		}
	}
	full := fmt.Sprintf("Crashlytics API HTTP %d %s: %s", status, ge.Error.Status, msg)
	proj := c.Quota
	if proj == "" {
		proj = "<project>"
	}
	disabled := strings.Contains(msg, "has not been used in project") || strings.Contains(msg, "is disabled")
	for _, d := range ge.Error.Details {
		if d.Reason == "SERVICE_DISABLED" {
			disabled = true
			if p := strings.TrimPrefix(d.Metadata["consumer"], "projects/"); p != "" {
				proj = p
			}
		}
	}
	switch {
	case disabled:
		return &CodedError{Code: CodeHumanActionRequired, Message: full,
			Suggestion: fmt.Sprintf("enable the API: `gcloud services enable firebasecrashlytics.googleapis.com --project %s`, wait a few minutes, retry", proj)}
	case status == http.StatusUnauthorized:
		return &CodedError{Code: CodeAuthFailed, Message: full, Suggestion: "the access token was rejected; check the credentials"}
	case status == http.StatusForbidden:
		member := "user:<your-account>"
		if c.Creds != nil && c.Creds.Principal != "" {
			member = "serviceAccount:" + c.Creds.Principal
		}
		return &CodedError{Code: CodeHumanActionRequired, Message: full,
			Suggestion: fmt.Sprintf("grant the Firebase Crashlytics Viewer role, then retry: `gcloud projects add-iam-policy-binding %s --member=%s --role=roles/firebasecrashlytics.viewer` (or use credentials that already have access, e.g. gcloud application-default credentials)", proj, member)}
	case status == http.StatusNotFound:
		return &CodedError{Code: CodeNotFound, Message: full, Suggestion: "check the Firebase App ID; the app needs Crashlytics data"}
	}
	return &CodedError{Code: CodeCrashlyticsAPI, Message: full, Suggestion: "retry; --days must be within 1-90"}
}

// CrashlyticsANR is the Crashlytics half of the anr result.
type CrashlyticsANR struct {
	ANREvents     int64
	ANRUsers      int64
	ANRIssues     int
	TotalSessions int64
	TotalUsers    int64
}

// FetchCrashlyticsANR sums ANR events/users over the window and reads the
// app-wide session/user totals (from an unfiltered topIssues page).
func (c *CrashlyticsClient) FetchCrashlyticsANR(ctx context.Context, appID string, start, end time.Time) (CrashlyticsANR, error) {
	var out CrashlyticsANR
	totals, err := c.topIssues(ctx, appID, start, end, "", 1, "")
	if err != nil {
		return out, err
	}
	for _, g := range totals.Groups {
		for _, m := range g.Metrics {
			if int64(m.TotalSessionsCount) > out.TotalSessions {
				out.TotalSessions, out.TotalUsers = int64(m.TotalSessionsCount), int64(m.TotalUsersCount)
			}
		}
	}
	token := ""
	for page := 0; page < 10; page++ {
		r, err := c.topIssues(ctx, appID, start, end, "ANR", 100, token)
		if err != nil {
			return out, err
		}
		for _, g := range r.Groups {
			out.ANRIssues++
			if len(g.Metrics) > 0 {
				m := g.Metrics[0]
				out.ANREvents += int64(m.EventsCount)
				u := int64(m.ImpactedUsersCount)
				if u == 0 {
					u = int64(m.ImpactedUsers)
				}
				out.ANRUsers += u
				if int64(m.TotalSessionsCount) > out.TotalSessions {
					out.TotalSessions, out.TotalUsers = int64(m.TotalSessionsCount), int64(m.TotalUsersCount)
				}
			}
		}
		if r.NextPageToken == "" {
			break
		}
		token = r.NextPageToken
	}
	return out, nil
}
