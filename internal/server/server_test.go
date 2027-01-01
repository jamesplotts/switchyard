package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"switchyard/internal/config"
	"switchyard/internal/manager"
)

func newLocalReq(method, target string, body []byte) *http.Request {
	var r *http.Request
	if body != nil {
		r = httptest.NewRequest(method, "http://127.0.0.1:17420"+target, bytes.NewReader(body))
	} else {
		r = httptest.NewRequest(method, "http://127.0.0.1:17420"+target, nil)
	}
	r.Host = "127.0.0.1:17420"
	return r
}

func TestServerBootstrapAndSecurity(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	modsDir := filepath.Join(base, "Mods")

	// Seed a sample unmanaged mod inside ModsDir with a GitHub url in Info.json.
	sampleDir := filepath.Join(modsDir, "Conductor")
	if err := os.MkdirAll(sampleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	infoJSON := `{"identifier":"jamesplotts/conductor","version":"0.2.12","name":"Conductor","author":"jamesplotts","url":"https://github.com/jamesplotts/conductor","assemblies":["Conductor.dll"]}`
	if err := os.WriteFile(filepath.Join(sampleDir, "Info.json"), []byte(infoJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := config.OpenStore(dataDir, modsDir)
	if err != nil {
		t.Fatal(err)
	}
	mgr := manager.New(store)
	srv := New(mgr, "0.1.0-test", nil)

	// 1. Embedded index.html serves cleanly with defensive headers.
	req := newLocalReq("GET", "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "SWITCHYARD") {
		t.Fatalf("expected embedded index.html, got status %d", rec.Code)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("missing security headers: %+v", rec.Header())
	}

	// 2. DNS rebinding check: reject non-loopback Host header even on GET.
	rebindReq := httptest.NewRequest("GET", "http://evil.example.com:17420/api/bootstrap", nil)
	rebindReq.Host = "evil.example.com:17420"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, rebindReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for DNS rebinding Host, got %d", rec.Code)
	}

	// 3. Bootstrap endpoint returns settings & version.
	req = newLocalReq("GET", "/api/bootstrap", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap status = %d", rec.Code)
	}
	var boot map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &boot); err != nil {
		t.Fatal(err)
	}
	if boot["version"] != "0.1.0-test" {
		t.Fatalf("unexpected version: %v", boot["version"])
	}

	// 4. Detected endpoint finds unmanaged Conductor mod and marks it registerable.
	req = newLocalReq("GET", "/api/detected", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("detected status = %d", rec.Code)
	}
	var det struct {
		Mods []manager.DetectedModView `json:"mods"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &det); err != nil {
		t.Fatal(err)
	}
	if len(det.Mods) != 1 || !det.Mods[0].CanRegisterRepo || det.Mods[0].DetectedRepoURL != "https://github.com/jamesplotts/conductor" {
		t.Fatalf("unexpected detected mods: %+v", det.Mods)
	}

	// 5. Mutating POST without X-Switchyard-Request custom header is rejected (blocks HTML form CSRF).
	req = newLocalReq("POST", "/api/mods/check-all", []byte(`{}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without X-Switchyard-Request header, got %d", rec.Code)
	}

	// 6. Cross-origin Origin header is rejected even with custom header.
	req = newLocalReq("POST", "/api/mods/check-all", []byte(`{}`))
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", rec.Code)
	}

	// 7. Cross-site Sec-Fetch-Site is rejected.
	req = newLocalReq("POST", "/api/mods/check-all", []byte(`{}`))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Sec-Fetch-Site, got %d", rec.Code)
	}

	// 8. Legitimate localhost settings update succeeds and masks tokens.
	req = newLocalReq("PUT", "/api/settings", []byte(`{"githubToken":"ghp_supersecret"}`))
	req.Header.Set("Origin", "http://127.0.0.1:17420")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings PUT status = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "ghp_supersecret") {
		t.Fatalf("settings response leaked raw GitHub token!")
	}
	if !strings.Contains(rec.Body.String(), `"hasGitHubToken":true`) {
		t.Fatalf("expected hasGitHubToken:true in response, got %s", rec.Body.String())
	}

	// 9. Import local-only mod (no Git URL) from Mods folder and toggle Disable -> Enable.
	localModDir := filepath.Join(modsDir, "ThirdPartyPack")
	if err := os.MkdirAll(localModDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localModDir, "Info.json"), []byte(`{"identifier":"thirdparty/pack","version":"1.2.3","name":"Third Party Pack"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	req = newLocalReq("POST", "/api/detected/import", []byte(`{"includeLocal":true,"folderName":"ThirdPartyPack"}`))
	req.Header.Set("Origin", "http://127.0.0.1:17420")
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import detected status = %d: %s", rec.Code, rec.Body.String())
	}
	var impResp struct {
		Result manager.ImportDetectedResult `json:"result"`
		Mods   []manager.ModView            `json:"mods"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &impResp); err != nil {
		t.Fatal(err)
	}
	if impResp.Result.ImportedLocal != 1 || len(impResp.Mods) != 1 || impResp.Mods[0].ResolvedProvider != "local" || impResp.Mods[0].Status != "local" {
		t.Fatalf("unexpected local import result: %+v", impResp)
	}
	localID := impResp.Mods[0].ID

	// Disable then re-enable the imported local mod.
	req = newLocalReq("POST", "/api/mods/"+localID+"/disable", []byte(`{}`))
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable local mod failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(localModDir); !os.IsNotExist(err) {
		t.Fatalf("expected ThirdPartyPack moved out of ModsDir when disabled")
	}

	req = newLocalReq("POST", "/api/mods/"+localID+"/enable", []byte(`{}`))
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable local mod failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(localModDir, "Info.json")); err != nil {
		t.Fatalf("expected ThirdPartyPack restored to ModsDir when re-enabled")
	}
}

func TestGameOpenModAndSiteLookup(t *testing.T) {
	base := t.TempDir()
	store, err := config.OpenStore(filepath.Join(base, "data"), filepath.Join(base, "Mods"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSiteCatalog(
		[]string{"brakeman"},
		[]config.SiteMod{{
			Slug:       "brakeman",
			Identifier: "jamesplotts/brakeman",
			Title:      "Brakeman",
			Tagline:    "Brakeman on the radio while switching.",
			Repo:       "https://github.com/jamesplotts/brakeman",
			URL:        "https://railroadermods.com/mod/brakeman",
		}},
		"2026-12-13T12:00:00Z",
	); err != nil {
		t.Fatal(err)
	}
	mgr := manager.New(store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var opened string
	mgr.StartGameLink(ctx, func(u string) error {
		opened = u
		return nil
	}, nil)
	srv := New(mgr, "0.5.0-test", nil)

	// Open specific mod in Switchyard Discover tab.
	req := newLocalReq("POST", "/api/game/open-mod", []byte(`{"slug":"brakeman"}`))
	req.Header.Set("X-Switchyard-Request", "1")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("open-mod status = %d: %s", rec.Code, rec.Body.String())
	}
	wantURL := "http://127.0.0.1:17420/?view=discover&mod=brakeman"
	if opened != wantURL {
		t.Fatalf("opened = %q, want %q", opened, wantURL)
	}

	// Empty slug opens Discover news list.
	req = newLocalReq("POST", "/api/game/open-mod", []byte(`{}`))
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || opened != "http://127.0.0.1:17420/?view=discover" {
		t.Fatalf("empty open-mod status=%d opened=%q", rec.Code, opened)
	}

	// Invalid slug is rejected.
	req = newLocalReq("POST", "/api/game/open-mod", []byte(`{"slug":"../evil"}`))
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid slug, got %d", rec.Code)
	}

	// Site mod lookup returns the stored description and link.
	req = newLocalReq("GET", "/api/site/mod/brakeman", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("site mod lookup status = %d: %s", rec.Code, rec.Body.String())
	}
	var detail manager.SiteModDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Title != "Brakeman" || detail.Tagline != "Brakeman on the radio while switching." || detail.URL != "https://railroadermods.com/mod/brakeman" || !detail.IsNew {
		t.Fatalf("unexpected site mod detail: %+v", detail)
	}

	// Upload-only site mod (empty repo) returns a clear error if queued via /api/game/queue-new.
	if err := store.SetSiteCatalog(
		[]string{"brakeman", "upload-only"},
		[]config.SiteMod{{
			Slug:  "upload-only",
			Title: "Upload Only Mod",
			URL:   "https://railroadermods.com/mod/upload-only",
		}},
		"2026-12-31T12:00:00Z",
	); err != nil {
		t.Fatal(err)
	}
	req = newLocalReq("POST", "/api/game/queue-new", []byte(`{"slug":"upload-only","queue":true}`))
	req.Header.Set("X-Switchyard-Request", "1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("queue-new upload-only status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "no linked Git repository") {
		t.Fatalf("queue-new upload-only body = %s, want clear repo error", rec.Body.String())
	}
}
