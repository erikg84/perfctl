package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var binPath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "perfctl-bin")
	if err != nil {
		panic(err)
	}
	binPath = filepath.Join(dir, "perfctl")
	if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type envelope struct {
	SchemaVersion string          `json:"schema_version"`
	Verdict       string          `json:"verdict"`
	Result        json.RawMessage `json:"result"`
	Error         *struct {
		Code       string `json:"code"`
		Message    string `json:"message"`
		Suggestion string `json:"suggestion"`
	} `json:"error"`
}

func run(t *testing.T, env []string, args ...string) (envelope, int, string) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	var e envelope
	if jerr := json.Unmarshal(stdout.Bytes(), &e); jerr != nil || e.SchemaVersion != "1" {
		t.Fatalf("stdout is not a v1 envelope (%v):\n%s\nstderr: %s", jerr, stdout.String(), stderr.String())
	}
	return e, code, stdout.String() + stderr.String()
}

func fixture(t *testing.T, api http.HandlerFunc) []string {
	t.Helper()
	home := t.TempDir()
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 3600})
	}))
	t.Cleanup(tokenSrv.Close)
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("non-GET %s", r.Method)
		}
		api(w, r)
	}))
	t.Cleanup(apiSrv.Close)
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	sa, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "sa@demo.iam.gserviceaccount.com", "token_uri": tokenSrv.URL,
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	_ = os.WriteFile(filepath.Join(home, "sa.json"), sa, 0o600)
	reg, _ := json.Marshal(map[string]any{"apps": map[string]any{"demo": map[string]any{
		"firebase_project": "demo-proj", "android_package": "org.example.demo", "firebase_app_id_android": "1:111:android:aaa"}}})
	_ = os.WriteFile(filepath.Join(home, "apps.json"), reg, 0o600)
	return []string{"HOME=" + home, "GOOGLE_APPLICATION_CREDENTIALS=" + filepath.Join(home, "sa.json"),
		"FIREBASE_APPS_FILE=" + filepath.Join(home, "apps.json"), "PERFCTL_CRASHLYTICS_API_BASE=" + apiSrv.URL + "/v1alpha"}
}

func TestANRByAlias(t *testing.T) {
	env := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		m := map[string]any{"eventsCount": "2", "impactedUsersCount": "1", "totalUsersCount": "50", "totalSessionsCount": "400"}
		_ = json.NewEncoder(w).Encode(map[string]any{"groups": []any{map[string]any{"metrics": []any{m}, "issue": map[string]any{"id": "a"}}}})
	})
	e, code, out := run(t, env, "anr", "--app", "demo", "--days", "30", "--local=false", "--json")
	if code != 0 || e.Verdict != "pass" {
		t.Fatalf("%d %s", code, out)
	}
	var r map[string]any
	_ = json.Unmarshal(e.Result, &r)
	if r["anr_rate_percent"] != 0.5 || r["anr_count"] != 2.0 || r["package_name"] != "org.example.demo" || r["source"] != "crashlytics_rest_v1alpha" {
		t.Fatalf("result %v", r)
	}
}

func TestANRErrorEnvelopes(t *testing.T) {
	env := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"status": "PERMISSION_DENIED", "message": "The caller does not have permission"}})
	})
	clean := []string{"HOME=" + t.TempDir()}
	for _, tc := range []struct {
		name string
		env  []string
		args []string
		code string
		exit int
	}{
		{"missing app", env, []string{"anr", "--json"}, "MISSING_ARG", 2},
		{"bad days", env, []string{"anr", "--app", "demo", "--days", "200", "--json"}, "MISSING_ARG", 2},
		{"unknown app", env, []string{"anr", "--app", "org.unknown", "--local=false", "--json"}, "UNKNOWN_APP", 3},
		{"no creds", clean, []string{"anr", "--app", "x", "--firebase-app", "1:111:android:aaa", "--local=false", "--json"}, "MISSING_CREDENTIALS", 1},
		{"forbidden", env, []string{"anr", "--app", "demo", "--local=false", "--json"}, "HUMAN_ACTION_REQUIRED", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, exit, out := run(t, tc.env, tc.args...)
			if e.Verdict != "fail" || e.Error == nil || e.Error.Code != tc.code || exit != tc.exit {
				t.Fatalf("exit %d %+v\n%s", exit, e.Error, out)
			}
			if tc.name == "forbidden" && !strings.Contains(e.Error.Suggestion, "--member=serviceAccount:sa@demo.iam.gserviceaccount.com --role=roles/firebasecrashlytics.viewer") {
				t.Errorf("suggestion %s", e.Error.Suggestion)
			}
			if strings.Contains(out, "\\u003c") {
				t.Errorf("JSON must not HTML-escape: %s", out)
			}
		})
	}
}

func TestANRNeverRunsFirebaseCLI(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "called")
	_ = os.WriteFile(filepath.Join(dir, "firebase"), []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755)
	env := fixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	cmd := exec.Command(binPath, "anr", "--app", "demo", "--local=false", "--json")
	cmd.Env = append([]string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}, env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("perfctl anr invoked the firebase CLI")
	}
}
