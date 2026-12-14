package perfctl

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const appID = "1:111:android:aaa"

func writeJSONFile(t *testing.T, dir, name string, v any) string {
	t.Helper()
	b, _ := json.Marshal(v)
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func registry(t *testing.T) string {
	return writeJSONFile(t, t.TempDir(), "apps.json", map[string]any{"apps": map[string]any{
		"demo": map[string]any{"firebase_project": "demo-proj", "android_package": "org.example.demo", "firebase_app_id_android": appID},
	}})
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func group(errType, events, users, totalUsers, totalSessions string) map[string]any {
	m := map[string]any{"eventsCount": events, "impactedUsersCount": users}
	if totalSessions != "" {
		m["totalUsersCount"], m["totalSessionsCount"] = totalUsers, totalSessions
	}
	return map[string]any{"metrics": []any{m}, "issue": map[string]any{"id": "i-" + events, "errorType": errType}}
}

// fakeClient returns an ANROptions.NewClient seam backed by an httptest server.
func fakeClient(t *testing.T, kind string, h http.HandlerFunc) func(CrashlyticsTarget) (*CrashlyticsClient, error) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("non-GET %s: must be read-only", r.Method)
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return func(tg CrashlyticsTarget) (*CrashlyticsClient, error) {
		q := tg.ProjectID
		if q == "" {
			q = tg.ProjectNumber
		}
		return &CrashlyticsClient{Base: srv.URL + "/v1alpha", HTTP: srv.Client(), Creds: StaticCredentials("tok", kind), Quota: q}, nil
	}
}

func now() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }

func noLocal(string) ([]string, error) { return nil, nil }

func TestRunANRComputesRates(t *testing.T) {
	newClient := fakeClient(t, "authorized_user", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1alpha/projects/111/apps/"+appID+"/reports/topIssues" {
			t.Errorf("path %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("filter.interval.start_time") != "2026-11-14T12:00:00Z" || q.Get("filter.interval.end_time") != "2026-12-14T12:00:00Z" {
			t.Errorf("window %v", q)
		}
		if r.Header.Get("x-goog-user-project") != "demo-proj" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("headers %v", r.Header)
		}
		switch q.Get("filter.issue.error_types") {
		case "":
			respond(w, 200, map[string]any{"groups": []any{group("FATAL", "9", "3", "200", "1000")}})
		case "ANR":
			if q.Get("page_token") == "" {
				respond(w, 200, map[string]any{"groups": []any{group("ANR", "4", "2", "200", "1000")}, "nextPageToken": "p2"})
				return
			}
			respond(w, 200, map[string]any{"groups": []any{group("ANR", "1", "1", "200", "1000")}})
		default:
			t.Errorf("unexpected filter %v", q)
		}
	})
	res, err := RunANR(ANROptions{Package: "demo", AppsFile: registry(t), Days: 30, ThresholdPercent: 1.0, Local: true, Now: now, NewClient: newClient, LocalANRFn: noLocal})
	if err != nil {
		t.Fatal(err)
	}
	if res.PackageName != "org.example.demo" || res.FirebaseAppID != appID || res.Alias != "demo" || res.ProjectID != "demo-proj" {
		t.Errorf("identity %+v", res)
	}
	if *res.ANRCount != 5 || *res.ANRUsers != 3 || *res.ANRIssues != 2 || res.SessionCount != 1000 || res.UserCount != 200 {
		t.Errorf("counts %+v", res)
	}
	if *res.ANRRate != 0.5 || *res.ANRUserRate != 1.5 || !res.PassThreshold || res.Source != CrashlyticsSource {
		t.Errorf("rates %v %v pass=%v src=%s", *res.ANRRate, *res.ANRUserRate, res.PassThreshold, res.Source)
	}
	res2, _ := RunANR(ANROptions{Package: "org.example.demo", AppsFile: registry(t), Days: 30, ThresholdPercent: 0.4, Now: now, NewClient: newClient})
	if res2.PassThreshold {
		t.Errorf("0.5%% > 0.4%% must fail the threshold")
	}
}

func TestRunANRZeroIsReportedAndUnknownRateNoted(t *testing.T) {
	newClient := fakeClient(t, "service_account", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-user-project") != "" {
			t.Errorf("service accounts must not send x-goog-user-project")
		}
		respond(w, 200, map[string]any{})
	})
	res, err := RunANR(ANROptions{FirebaseAppID: appID, Package: "org.x", Days: 7, Now: now, NewClient: newClient})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), `"anr_count":0`) {
		t.Errorf("zero ANR count must be present: %s", b)
	}
	if res.ANRRate != nil || res.Note == "" {
		t.Errorf("rate must be unknown with a note when totals are missing: %s", b)
	}
	res, _ = RunANR(ANROptions{FirebaseAppID: appID, Package: "org.x", Days: 7, ThresholdPercent: 1, Now: now, NewClient: newClient})
	if res.PassThreshold {
		t.Errorf("threshold cannot pass without a rate")
	}
}

func TestRunANRErrorsAreCoded(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   any
		kind   string
		code   string
		substr string
	}{
		{"disabled", 403, map[string]any{"error": map[string]any{"status": "PERMISSION_DENIED", "message": "Firebase Crashlytics API has not been used in project demo-proj before or it is disabled.",
			"details": []any{map[string]any{"reason": "SERVICE_DISABLED", "metadata": map[string]any{"consumer": "projects/demo-proj"}}}}},
			"service_account", CodeHumanActionRequired, "gcloud services enable firebasecrashlytics.googleapis.com --project demo-proj"},
		{"forbidden", 403, map[string]any{"error": map[string]any{"status": "PERMISSION_DENIED", "message": "The caller does not have permission"}},
			"service_account", CodeHumanActionRequired, "--role=roles/firebasecrashlytics.viewer"},
		{"unauth", 401, map[string]any{"error": map[string]any{"status": "UNAUTHENTICATED"}}, "service_account", CodeAuthFailed, ""},
		{"notfound", 404, map[string]any{"error": map[string]any{"status": "NOT_FOUND"}}, "service_account", CodeNotFound, ""},
		{"server", 500, map[string]any{"error": map[string]any{"status": "INTERNAL"}}, "service_account", CodeCrashlyticsAPI, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nc := fakeClient(t, tc.kind, func(w http.ResponseWriter, r *http.Request) { respond(w, tc.status, tc.body) })
			_, err := RunANR(ANROptions{Package: "demo", AppsFile: registry(t), Days: 7, Now: now, NewClient: nc})
			ce := AsCoded(err, "", "")
			if ce.Code != tc.code || !strings.Contains(ce.Suggestion, tc.substr) {
				t.Fatalf("got %+v", ce)
			}
		})
	}
}

func TestRunANRUnknownApp(t *testing.T) {
	reg := registry(t)
	_, err := RunANR(ANROptions{Package: "org.unknown", AppsFile: reg, Days: 7, Local: true, Now: now, LocalANRFn: noLocal})
	if ce := AsCoded(err, "", ""); ce.Code != CodeUnknownApp || !strings.Contains(ce.Suggestion, "--firebase-app") {
		t.Fatalf("got %+v", ce)
	}
	res, err := RunANR(ANROptions{Package: "org.unknown", AppsFile: reg, Days: 7, Local: true, Now: now,
		LocalANRFn: func(string) ([]string, error) { return []string{"ANR in org.unknown"}, nil }})
	if err != nil || res.Source != "adb_local" || res.CrashlyticsSkipped == "" {
		t.Fatalf("local-only result %+v %v", res, err)
	}
}

func TestRunANRUsage(t *testing.T) {
	if _, err := RunANR(ANROptions{}); AsCoded(err, "", "").Code != CodeUsage {
		t.Errorf("err %v", err)
	}
	if _, err := RunANR(ANROptions{Package: "demo", Days: 120}); AsCoded(err, "", "").Code != CodeUsage {
		t.Errorf("err %v", err)
	}
	if _, err := RunANR(ANROptions{Package: "x", FirebaseAppID: "nope", Days: 7, AppsFile: filepath.Join(t.TempDir(), "none.json")}); AsCoded(err, "", "").Code != CodeUsage {
		t.Errorf("bad --firebase-app err %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, []byte("{"), 0o600)
	if _, err := RunANR(ANROptions{Package: "demo", Days: 7, AppsFile: bad}); AsCoded(err, "", "").Code != CodeUsage {
		t.Errorf("invalid registry err %v", err)
	}
}

func TestResolveCrashlyticsTargetPrecedence(t *testing.T) {
	reg := registry(t)
	tg, err := ResolveCrashlyticsTarget(reg, "demo", "", "override", "env")
	if err != nil || tg.ProjectID != "override" || tg.Package != "org.example.demo" || tg.ProjectNumber != "111" {
		t.Errorf("%+v %v", tg, err)
	}
	tg, _ = ResolveCrashlyticsTarget(reg, "org.example.demo", "", "", "env")
	if tg.ProjectID != "demo-proj" || tg.Alias != "demo" {
		t.Errorf("%+v", tg)
	}
	tg, _ = ResolveCrashlyticsTarget(reg, "org.other", "1:222:android:b", "", "env")
	if tg.AppID != "1:222:android:b" || tg.ProjectID != "env" || tg.Package != "org.other" {
		t.Errorf("%+v", tg)
	}
}

func TestFindGoogleCredentials(t *testing.T) {
	home := t.TempDir()
	if _, err := FindGoogleCredentials(func(k string) string { return map[string]string{"HOME": home}[k] }, nil); AsCoded(err, "", "").Code != CodeMissingCredentials {
		t.Fatalf("err %v", err)
	}
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || strings.Count(r.Form.Get("assertion"), ".") != 2 {
			t.Errorf("form %v", r.Form)
		}
		respond(w, 200, map[string]any{"access_token": "tok-sa", "expires_in": 3600})
	}))
	defer tokenSrv.Close()
	sa := writeJSONFile(t, home, "sa.json", map[string]string{"type": "service_account", "client_email": "sa@x.iam.gserviceaccount.com",
		"token_uri": tokenSrv.URL, "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	c, err := FindGoogleCredentials(func(k string) string { return map[string]string{"PLAY_KEY_FILE": sa}[k] }, tokenSrv.Client())
	if err != nil || c.Source != "PLAY_KEY_FILE" || c.Principal != "sa@x.iam.gserviceaccount.com" {
		t.Fatalf("%+v %v", c, err)
	}
	if tok, err := c.Token(context.Background()); err != nil || tok != "tok-sa" {
		t.Fatalf("token %q %v", tok, err)
	}
	b, _ := json.Marshal(c)
	if strings.Contains(string(b), "PRIVATE KEY") || strings.Contains(string(b), "tok-sa") {
		t.Fatalf("credentials JSON leaks secrets: %s", b)
	}
}

func TestDiagFirebaseInformational(t *testing.T) {
	home := t.TempDir()
	old := envGet
	t.Cleanup(func() { envGet = old })
	envGet = func(k string) string { return map[string]string{"HOME": home}[k] }
	d := RunDiag()
	for _, c := range d.Checks {
		switch c.Name {
		case "firebase":
			if c.Required || c.Code != CodeUnsupportedFirebaseCLI {
				t.Errorf("firebase check %+v", c)
			}
		case "google_credentials":
			if !c.Required || c.Available || c.Code != CodeMissingCredentials {
				t.Errorf("credentials check %+v", c)
			}
		case "firebase_project_id", "app_registry":
			if c.Required {
				t.Errorf("%s must be informational", c.Name)
			}
		}
	}
	if d.AllPass {
		t.Error("diag cannot pass without credentials")
	}
}
