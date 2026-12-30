package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"switchyard/internal/config"
	"switchyard/internal/manager"
)

func TestParseSwitchyardURI(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"switchyard://mod/sylvacrossover", "/?mod=sylvacrossover&view=discover"},
		{"switchyard://mod/quicktab?repo=https://github.com/jamesplotts/quicktab", "/?mod=quicktab&repo=https%3A%2F%2Fgithub.com%2Fjamesplotts%2Fquicktab&view=discover"},
		{"switchyard://install?mod=brakeman", "/?mod=brakeman&view=discover"},
		{"switchyard://install?repo=https://github.com/jamesplotts/sylvacrossover", "/?add=https%3A%2F%2Fgithub.com%2Fjamesplotts%2Fsylvacrossover&view=mods"},
		{"switchyard://discover", "/?view=discover"},
		{"switchyard://settings", "/?view=settings"},
		{"https://example.com", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := parseSwitchyardURI(tc.in); got != tc.want {
			t.Errorf("parseSwitchyardURI(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCLIAddViaRunningRegistersAndInstalls(t *testing.T) {
	var gotReq manager.RegisterRequest
	var gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/api/mods" {
			gotHeader = r.Header.Get("X-Switchyard-Request")
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(manager.ModView{
				ModSource: config.ModSource{
					ID:               "mod-1",
					RepoURL:          gotReq.RepoURL,
					InstalledVersion: "v1.0.0",
					LatestVersion:    "v1.0.0",
				},
				DisplayName:     "Sylva CrossOver",
				RepoDisplayPath: "jamesplotts/sylvacrossover",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	v, err := cliAddViaRunning(srv.URL, "https://github.com/jamesplotts/sylvacrossover", true)
	if err != nil {
		t.Fatalf("cliAddViaRunning failed: %v", err)
	}
	if gotHeader != "1" {
		t.Fatalf("expected X-Switchyard-Request=1, got %q", gotHeader)
	}
	if !gotReq.InstallNow || gotReq.RepoURL != "https://github.com/jamesplotts/sylvacrossover" {
		t.Fatalf("unexpected RegisterRequest: %+v", gotReq)
	}
	if v.DisplayName != "Sylva CrossOver" || v.InstalledVersion != "v1.0.0" {
		t.Fatalf("unexpected ModView: %+v", v)
	}
}

func TestCLIAddViaRunningAlreadyRegisteredInstalls(t *testing.T) {
	installedCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/mods":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "repository is already registered"})
		case r.Method == "GET" && r.URL.Path == "/api/mods":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"mods": []manager.ModView{{
					ModSource: config.ModSource{
						ID:      "mod-42",
						RepoURL: "https://github.com/jamesplotts/sylvacrossover",
					},
					RepoCanonicalURL: "https://github.com/jamesplotts/sylvacrossover",
				}},
			})
		case r.Method == "POST" && r.URL.Path == "/api/mods/mod-42/install":
			installedCalled = true
			_ = json.NewEncoder(w).Encode(manager.ModView{
				ModSource: config.ModSource{
					ID:               "mod-42",
					InstalledVersion: "v1.2.0",
					LatestVersion:    "v1.2.0",
				},
				DisplayName:     "Sylva CrossOver",
				RepoDisplayPath: "jamesplotts/sylvacrossover",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	v, err := cliAddViaRunning(srv.URL, "https://github.com/jamesplotts/sylvacrossover", true)
	if err != nil {
		t.Fatalf("expected install fallback to succeed, got: %v", err)
	}
	if !installedCalled || v.InstalledVersion != "v1.2.0" {
		t.Fatalf("expected install endpoint to be called; called=%v view=%+v", installedCalled, v)
	}
}

func TestRelaunchSelfUsesCapturedPathAfterBinarySwap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script relaunch test is unix-only")
	}
	dir := t.TempDir()
	binPath := filepath.Join(dir, "switchyard")
	outFile := filepath.Join(dir, "args.txt")

	// Simulate the old binary being replaced on disk by a new binary at the same path
	// (leaving the original inode renamed/unlinked).
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	capturedPath := binPath
	if err := os.Rename(binPath, binPath+".old"); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"$@\" > \"" + outFile + "\"\n"
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(binPath + ".old")

	if err := relaunchSelf(capturedPath, 17420, "/tmp/mods", "/tmp/data"); err != nil {
		t.Fatalf("relaunchSelf failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(outFile); err == nil && strings.TrimSpace(string(raw)) != "" {
			got := strings.TrimSpace(string(raw))
			want := "--no-browser --port=17420 --mods-dir /tmp/mods --data-dir /tmp/data"
			if got != want {
				t.Fatalf("relaunched args = %q, want %q", got, want)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for relaunched process to write %s", outFile)
}

func TestIsSwitchyardRunning(t *testing.T) {
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "app": "switchyard", "version": "0.7.7"})
			return
		}
		http.NotFound(w, r)
	}))
	defer healthSrv.Close()
	if ok, ver := runningSwitchyardInfo(healthSrv.URL); !ok || ver != "0.7.7" {
		t.Fatalf("expected (/api/health) ok=true ver=0.7.7, got ok=%v ver=%q", ok, ver)
	}

	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/bootstrap" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"version":"0.7.0"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer legacySrv.Close()
	if ok, ver := runningSwitchyardInfo(legacySrv.URL); !ok || ver != "0.7.0" {
		t.Fatalf("expected (/api/bootstrap) ok=true ver=0.7.0, got ok=%v ver=%q", ok, ver)
	}

	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "app": "something-else"})
			return
		}
		http.NotFound(w, r)
	}))
	defer otherSrv.Close()
	if isSwitchyardRunning(otherSrv.URL) {
		t.Fatal("expected non-Switchyard /api/health server not to match")
	}
}
