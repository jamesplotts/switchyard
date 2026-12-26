package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
