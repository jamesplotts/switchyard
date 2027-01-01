package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"switchyard/internal/appinstall"
	"switchyard/internal/config"
	"switchyard/internal/manager"
	"switchyard/internal/server/web"
)

// Server serves the embedded Switchyard UI and JSON/SSE API.
type Server struct {
	mgr       *manager.Manager
	version   string
	onQuit    func()
	onRestart func()
	mux       *http.ServeMux
}

// New constructs a configured HTTP handler for Switchyard.
func New(mgr *manager.Manager, version string, onQuit func()) *Server {
	s := &Server{
		mgr:     mgr,
		version: version,
		onQuit:  onQuit,
		mux:     http.NewServeMux(),
	}
	s.routes()
	return s
}

// SetOnRestart registers a callback invoked after a self-update replaces the binary on disk.
func (s *Server) SetOnRestart(fn func()) {
	s.onRestart = fn
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 1. Strict Host header check to prevent DNS rebinding attacks.
	if !isLocalHost(r.Host) {
		writeErr(w, http.StatusForbidden, "invalid Host header: Switchyard only accepts local loopback requests")
		return
	}

	// Defensive response headers.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")

	// 2. Hardened CSRF protection on all mutating requests:
	//    - Reject any non-local Origin header
	//    - Reject cross-site Sec-Fetch-Site headers
	//    - Require custom X-Switchyard-Request: 1 header (cannot be forged by HTML forms or cross-origin requests without CORS)
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		if origin := r.Header.Get("Origin"); origin != "" && !isLocalOrigin(origin) {
			writeErr(w, http.StatusForbidden, "cross-origin request blocked")
			return
		}
		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
			writeErr(w, http.StatusForbidden, "cross-site request blocked")
			return
		}
		if r.Header.Get("X-Switchyard-Request") != "1" {
			writeErr(w, http.StatusForbidden, "missing required X-Switchyard-Request header")
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

func isLocalHost(hostHeader string) bool {
	h := strings.TrimSpace(strings.ToLower(hostHeader))
	if h == "" {
		return false
	}
	host := h
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		host = parsedHost
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func isLocalOrigin(origin string) bool {
	o := strings.ToLower(strings.TrimSpace(origin))
	return strings.HasPrefix(o, "http://127.0.0.1:") ||
		strings.HasPrefix(o, "http://localhost:") ||
		strings.HasPrefix(o, "http://[::1]:") ||
		o == "http://127.0.0.1" ||
		o == "http://localhost" ||
		o == "http://[::1]"
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/bootstrap", s.handleBootstrap)
	s.mux.HandleFunc("GET /api/mods", s.handleListMods)
	s.mux.HandleFunc("POST /api/mods/probe", s.handleProbeMod)
	s.mux.HandleFunc("POST /api/mods", s.handleRegisterMod)
	s.mux.HandleFunc("POST /api/mods/check-all", s.handleCheckAll)
	s.mux.HandleFunc("POST /api/mods/update-all", s.handleUpdateAll)
	s.mux.HandleFunc("PATCH /api/mods/{id}", s.handlePatchMod)
	s.mux.HandleFunc("DELETE /api/mods/{id}", s.handleDeleteMod)
	s.mux.HandleFunc("POST /api/mods/{id}/check", s.handleCheckOne)
	s.mux.HandleFunc("POST /api/mods/{id}/install", s.handleInstallOne)
	s.mux.HandleFunc("POST /api/mods/{id}/enable", s.handleEnableMod)
	s.mux.HandleFunc("POST /api/mods/{id}/disable", s.handleDisableMod)
	s.mux.HandleFunc("POST /api/mods/{id}/uninstall", s.handleUninstallMod)
	s.mux.HandleFunc("POST /api/mods/{id}/link-repo", s.handleLinkRepo)
	s.mux.HandleFunc("GET /api/mods/{id}/backups", s.handleListBackups)
	s.mux.HandleFunc("POST /api/mods/{id}/rollback", s.handleRollbackMod)
	s.mux.HandleFunc("GET /api/detected", s.handleDetected)
	s.mux.HandleFunc("POST /api/detected/import", s.handleImportDetected)
	s.mux.HandleFunc("DELETE /api/detected/{folder}", s.handleDeleteDetected)
	s.mux.HandleFunc("GET /api/discover/github", s.handleDiscoverGitHub)
	s.mux.HandleFunc("GET /api/discover/dependency", s.handleDiscoverDependency)
	s.mux.HandleFunc("GET /api/pack/export", s.handleExportPack)
	s.mux.HandleFunc("POST /api/pack/import", s.handleImportPack)
	s.mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	s.mux.HandleFunc("PUT /api/settings", s.handlePutSettings)
	s.mux.HandleFunc("GET /api/watch", s.handleWatchStatus)
	s.mux.HandleFunc("POST /api/watch/scan", s.handleWatchScan)
	s.mux.HandleFunc("POST /api/watch/install", s.handleWatchInstall)
	s.mux.HandleFunc("POST /api/watch/dismiss", s.handleWatchDismiss)
	s.mux.HandleFunc("POST /api/watch/suggest-choice", s.handleWatchSuggestChoice)
	s.mux.HandleFunc("GET /api/app-install/status", s.handleAppInstallStatus)
	s.mux.HandleFunc("POST /api/app-install", s.handleAppInstall)
	s.mux.HandleFunc("POST /api/app-uninstall", s.handleAppUninstall)
	s.mux.HandleFunc("POST /api/open-folder", s.handleOpenFolder)
	s.mux.HandleFunc("GET /api/events", s.handleEvents)
	s.mux.HandleFunc("POST /api/shutdown", s.handleShutdown)
	s.mux.HandleFunc("GET /api/self-update", s.handleSelfUpdateStatus)
	s.mux.HandleFunc("POST /api/self-update/check", s.handleSelfUpdateCheck)
	s.mux.HandleFunc("POST /api/self-update/apply", s.handleSelfUpdateApply)

	// In-game Switchyard Link mod
	s.mux.HandleFunc("GET /api/game/status", s.handleGameStatus)
	s.mux.HandleFunc("POST /api/game/check", s.handleGameCheck)
	s.mux.HandleFunc("POST /api/game/queue", s.handleGameQueue)
	s.mux.HandleFunc("POST /api/game/heartbeat", s.handleGameHeartbeat)
	s.mux.HandleFunc("POST /api/game/exit", s.handleGameExit)
	s.mux.HandleFunc("POST /api/site/dismiss", s.handleSiteDismiss)
	s.mux.HandleFunc("GET /api/site/mod/{slug}", s.handleSiteMod)
	s.mux.HandleFunc("POST /api/repo-map/suggest", s.handleSuggestRepoMap)
	s.mux.HandleFunc("POST /api/game/queue-new", s.handleGameQueueNew)
	s.mux.HandleFunc("POST /api/game/queue-watch", s.handleGameQueueWatch)
	s.mux.HandleFunc("POST /api/game/open-mod", s.handleGameOpenMod)
	s.mux.HandleFunc("POST /api/game/open-ui", s.handleGameOpenUI)

	// Embedded static UI.
	staticFS, _ := fs.Sub(web.Assets, ".")
	fileServer := http.FileServer(http.FS(staticFS))
	s.mux.Handle("/", fileServer)
}

type safeSettings struct {
	ModsDir                 string `json:"modsDir"`
	WatchDir                string `json:"watchDir"`
	WatchAutoInstall        bool   `json:"watchAutoInstall"`
	WatchDeleteAfterInstall bool   `json:"watchDeleteAfterInstall"`
	WatchAutoSuggestLinks   bool   `json:"watchAutoSuggestLinks"`
	WatchAutoSuggestAsked   bool   `json:"watchAutoSuggestAsked"`
	HasGitHubToken          bool   `json:"hasGitHubToken"`
	HasGitLabToken          bool   `json:"hasGitLabToken"`
	HasGiteaToken           bool   `json:"hasGiteaToken"`
	CheckOnStartup          bool   `json:"checkOnStartup"`
	MaxBackupsPerMod        int    `json:"maxBackupsPerMod"`
}

func toSafeSettings(st config.Settings) safeSettings {
	return safeSettings{
		ModsDir:                 st.ModsDir,
		WatchDir:                st.WatchDir,
		WatchAutoInstall:        st.WatchAutoInstall,
		WatchDeleteAfterInstall: st.WatchDeleteAfterInstall,
		WatchAutoSuggestLinks:   st.WatchAutoSuggestLinks,
		WatchAutoSuggestAsked:   st.WatchAutoSuggestAsked,
		HasGitHubToken:          strings.TrimSpace(st.GitHubToken) != "",
		HasGitLabToken:          strings.TrimSpace(st.GitLabToken) != "",
		HasGiteaToken:           strings.TrimSpace(st.GiteaToken) != "",
		CheckOnStartup:          st.CheckOnStartup,
		MaxBackupsPerMod:        st.MaxBackupsPerMod,
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"app":     "switchyard",
		"version": s.version,
	})
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version":    s.version,
		"settings":   toSafeSettings(s.mgr.Store().Settings()),
		"system":     s.mgr.SystemInfo(),
		"appInstall": appinstall.GetStatus(),
		"mods":       s.mgr.ListModViews(),
		"logs":       s.mgr.Logs(),
		"site":       s.mgr.SiteNews(),
		"watch":      s.mgr.WatchStatus(),
		"selfUpdate": s.mgr.SelfUpdateStatus(s.version),
	})
}

func (s *Server) handleListMods(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"mods":       s.mgr.ListModViews(),
		"system":     s.mgr.SystemInfo(),
		"site":       s.mgr.SiteNews(),
		"watch":      s.mgr.WatchStatus(),
		"selfUpdate": s.mgr.SelfUpdateStatus(s.version),
	})
}

func (s *Server) handleProbeMod(w http.ResponseWriter, r *http.Request) {
	var req manager.RegisterRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	rel, err := s.mgr.ProbeRepo(ctx, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rel)
}

func (s *Server) handleRegisterMod(w http.ResponseWriter, r *http.Request) {
	var req manager.RegisterRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	v, err := s.mgr.RegisterMod(ctx, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) handlePatchMod(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var patch manager.ModConfigPatch
	if err := decodeJSON(r, &patch); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	v, err := s.mgr.UpdateModConfig(ctx, id, patch)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteMod(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deleteFiles := r.URL.Query().Get("deleteFiles") == "true"
	if err := s.mgr.RemoveSource(id, deleteFiles); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCheckOne(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	v, err := s.mgr.CheckOne(ctx, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleCheckAll(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	views := s.mgr.CheckAll(ctx)
	selfUpd := s.mgr.CheckSelfUpdate(ctx, s.version)
	writeJSON(w, http.StatusOK, map[string]any{
		"mods":       views,
		"system":     s.mgr.SystemInfo(),
		"site":       s.mgr.SiteNews(),
		"watch":      s.mgr.WatchStatus(),
		"selfUpdate": selfUpd,
	})
}

func (s *Server) handleInstallOne(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	v, err := s.mgr.InstallOrUpdate(ctx, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleUpdateAll(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Minute)
	defer cancel()
	res := s.mgr.UpdateAll(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"updated":       res.Updated,
		"failed":        res.Failed,
		"skippedPinned": res.SkippedPinned,
		"errors":        res.Errors,
		"mods":          s.mgr.ListModViews(),
	})
}

func (s *Server) handleDiscoverGitHub(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	mode := r.URL.Query().Get("mode")
	sortBy := r.URL.Query().Get("sort")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	resp, err := s.mgr.DiscoverGitHub(ctx, q, mode, sortBy, page)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": resp,
		"system":  s.mgr.SystemInfo(),
	})
}

func (s *Server) handleDiscoverDependency(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "missing id query parameter")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	resp, err := s.mgr.DiscoverDependency(ctx, id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": resp,
		"system":  s.mgr.SystemInfo(),
	})
}

func (s *Server) handleEnableMod(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, err := s.mgr.SetEnabled(id, true)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDisableMod(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, err := s.mgr.SetEnabled(id, false)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleUninstallMod(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, err := s.mgr.Uninstall(id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	list, err := s.mgr.ListBackups(id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": list})
}

func (s *Server) handleRollbackMod(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		BackupID string `json:"backupId"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	v, err := s.mgr.RestoreBackup(id, body.BackupID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDetected(w http.ResponseWriter, r *http.Request) {
	s.mgr.EnsureSiteCatalog(r.Context())
	mods, err := s.mgr.ScanInstalledMods()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"modsDir": s.mgr.Store().Settings().ModsDir,
		"mods":    mods,
	})
}

func (s *Server) handleImportDetected(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IncludeLocal bool   `json:"includeLocal"`
		FolderName   string `json:"folderName"`
	}
	_ = decodeJSON(r, &body)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	s.mgr.EnsureSiteCatalog(ctx)
	res, err := s.mgr.ImportFromModsFolder(ctx, body.IncludeLocal, body.FolderName)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	detected, _ := s.mgr.ScanInstalledMods()
	writeJSON(w, http.StatusOK, map[string]any{
		"result":   res,
		"mods":     s.mgr.ListModViews(),
		"detected": detected,
	})
}

func (s *Server) handleDeleteDetected(w http.ResponseWriter, r *http.Request) {
	folder := r.PathValue("folder")
	if err := s.mgr.DeleteDetectedFolder(folder); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	detected, _ := s.mgr.ScanInstalledMods()
	writeJSON(w, http.StatusOK, map[string]any{
		"modsDir":  s.mgr.Store().Settings().ModsDir,
		"detected": detected,
	})
}

func (s *Server) handleLinkRepo(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req manager.RegisterRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	v, err := s.mgr.LinkRepo(ctx, id, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleExportPack(w http.ResponseWriter, r *http.Request) {
	pack := s.mgr.ExportPack()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="switchyard-mods-pack.json"`)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(pack)
}

func (s *Server) handleImportPack(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text    string               `json:"text"`
		Sources []manager.PackSource `json:"sources"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	sources := body.Sources
	rawText := strings.TrimSpace(body.Text)
	if len(sources) == 0 && rawText != "" {
		if strings.HasPrefix(rawText, "{") || strings.HasPrefix(rawText, "[") {
			// Try Switchyard pack JSON, or railroader-mods mods.json array!
			var pack manager.PackExport
			if err := json.Unmarshal([]byte(rawText), &pack); err == nil && len(pack.Sources) > 0 {
				sources = pack.Sources
			} else {
				var arr []struct {
					Repo    string `json:"repo"`
					RepoURL string `json:"repoUrl"`
					URL     string `json:"url"`
					Title   string `json:"title"`
					Name    string `json:"name"`
				}
				if err := json.Unmarshal([]byte(rawText), &arr); err == nil {
					for _, item := range arr {
						u := item.RepoURL
						if u == "" {
							u = item.Repo
						}
						if u == "" {
							u = item.URL
						}
						if u != "" {
							sources = append(sources, manager.PackSource{
								Name:    item.Title,
								RepoURL: u,
							})
						}
					}
				}
			}
		} else {
			for _, line := range strings.Split(rawText, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				sources = append(sources, manager.PackSource{RepoURL: line})
			}
		}
	}

	if len(sources) == 0 {
		writeErr(w, http.StatusBadRequest, "no valid repository URLs found in import input")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	res := s.mgr.BulkImport(ctx, sources)
	writeJSON(w, http.StatusOK, map[string]any{
		"result": res,
		"mods":   s.mgr.ListModViews(),
	})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": toSafeSettings(s.mgr.Store().Settings()),
		"system":   s.mgr.SystemInfo(),
	})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ModsDir                 *string `json:"modsDir"`
		WatchDir                *string `json:"watchDir"`
		WatchAutoInstall        *bool   `json:"watchAutoInstall"`
		WatchDeleteAfterInstall *bool   `json:"watchDeleteAfterInstall"`
		WatchAutoSuggestLinks   *bool   `json:"watchAutoSuggestLinks"`
		GitHubToken             *string `json:"githubToken"`
		ClearGitHubToken        bool    `json:"clearGitHubToken"`
		GitLabToken             *string `json:"gitlabToken"`
		ClearGitLabToken        bool    `json:"clearGitLabToken"`
		GiteaToken              *string `json:"giteaToken"`
		ClearGiteaToken         bool    `json:"clearGiteaToken"`
		CheckOnStartup          *bool   `json:"checkOnStartup"`
		MaxBackupsPerMod        *int    `json:"maxBackupsPerMod"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	prevWatchDir := manager.ResolveWatchDir(s.mgr.Store().Settings().WatchDir)
	updated, err := s.mgr.Store().UpdateSettings(func(st *config.Settings) {
		if body.ModsDir != nil {
			st.ModsDir = strings.TrimSpace(*body.ModsDir)
		}
		if body.WatchDir != nil {
			st.WatchDir = strings.TrimSpace(*body.WatchDir)
		}
		if body.WatchAutoInstall != nil {
			st.WatchAutoInstall = *body.WatchAutoInstall
		}
		if body.WatchDeleteAfterInstall != nil {
			st.WatchDeleteAfterInstall = *body.WatchDeleteAfterInstall
		}
		if body.WatchAutoSuggestLinks != nil {
			if st.WatchAutoSuggestLinks != *body.WatchAutoSuggestLinks {
				st.WatchAutoSuggestAsked = true
			}
			st.WatchAutoSuggestLinks = *body.WatchAutoSuggestLinks
		}
		if body.ClearGitHubToken {
			st.GitHubToken = ""
		} else if body.GitHubToken != nil && strings.TrimSpace(*body.GitHubToken) != "" {
			st.GitHubToken = strings.TrimSpace(*body.GitHubToken)
		}
		if body.ClearGitLabToken {
			st.GitLabToken = ""
		} else if body.GitLabToken != nil && strings.TrimSpace(*body.GitLabToken) != "" {
			st.GitLabToken = strings.TrimSpace(*body.GitLabToken)
		}
		if body.ClearGiteaToken {
			st.GiteaToken = ""
		} else if body.GiteaToken != nil && strings.TrimSpace(*body.GiteaToken) != "" {
			st.GiteaToken = strings.TrimSpace(*body.GiteaToken)
		}
		if body.CheckOnStartup != nil {
			st.CheckOnStartup = *body.CheckOnStartup
		}
		if body.MaxBackupsPerMod != nil && *body.MaxBackupsPerMod > 0 && *body.MaxBackupsPerMod <= 50 {
			st.MaxBackupsPerMod = *body.MaxBackupsPerMod
		}
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if manager.ResolveWatchDir(updated.WatchDir) != prevWatchDir {
		s.mgr.ResetWatchBaseline()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": toSafeSettings(updated),
		"mods":     s.mgr.ListModViews(),
		"watch":    s.mgr.WatchStatus(),
	})
}

func (s *Server) handleWatchStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.WatchStatus())
}

func (s *Server) handleWatchScan(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	found, err := s.mgr.ScanWatchFolder(ctx)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"found": found,
		"watch": s.mgr.WatchStatus(),
	})
}

func (s *Server) handleWatchInstall(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FileName string `json:"fileName"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	views, err := s.mgr.InstallWatchedZip(ctx, body.FileName)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"installed": views,
		"mods":      s.mgr.ListModViews(),
		"watch":     s.mgr.WatchStatus(),
	})
}

func (s *Server) handleWatchDismiss(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FileName string `json:"fileName"`
	}
	_ = decodeJSON(r, &body)
	s.mgr.DismissWatchedZip(body.FileName)
	writeJSON(w, http.StatusOK, map[string]any{
		"watch": s.mgr.WatchStatus(),
	})
}

func (s *Server) handleWatchSuggestChoice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode string `json:"mode"` // "enable", "once", or "dismiss"
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	msg, err := s.mgr.HandleWatchSuggestChoice(ctx, body.Mode)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"message":  msg,
		"settings": toSafeSettings(s.mgr.Store().Settings()),
		"watch":    s.mgr.WatchStatus(),
	})
}

func (s *Server) handleAppInstallStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, appinstall.GetStatus())
}

func (s *Server) handleAppInstall(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CreateDesktop bool `json:"createDesktop"`
	}
	_ = decodeJSON(r, &body)
	st, err := appinstall.Install(body.CreateDesktop)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAppUninstall(w http.ResponseWriter, r *http.Request) {
	st, err := appinstall.Uninstall()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleOpenFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	_ = decodeJSON(r, &body)
	target := strings.TrimSpace(body.Path)
	if target == "" {
		target = s.mgr.Store().Settings().ModsDir
	}
	if target == "" {
		writeErr(w, http.StatusBadRequest, "no folder path configured")
		return
	}
	target = filepath.Clean(target)
	// Restrict to ModsDir, DataDir, or WatchDir subpaths for safety (case-insensitive on Windows).
	modsDir := filepath.Clean(s.mgr.Store().Settings().ModsDir)
	dataDir := filepath.Clean(s.mgr.Store().DataDir())
	watchDir := manager.ResolveWatchDir(s.mgr.Store().Settings().WatchDir)
	allowed := isSubpathOrEqual(target, modsDir) || isSubpathOrEqual(target, dataDir) ||
		(watchDir != "" && isSubpathOrEqual(target, watchDir))
	if !allowed {
		writeErr(w, http.StatusForbidden, "can only open Railroader Mods, Watch, or Switchyard folders")
		return
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := openPathInOS(target); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": target})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.mgr.Subscribe()
	defer unsub()

	fmt.Fprintf(w, "event: ready\ndata: {}\n\n")
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
	}
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if s.onQuit != nil {
		go func() {
			time.Sleep(150 * time.Millisecond)
			s.onQuit()
		}()
	}
}

func (s *Server) handleSelfUpdateStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.SelfUpdateStatus(s.version))
}

func (s *Server) handleSelfUpdateCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.mgr.CheckSelfUpdate(ctx, s.version))
}

func (s *Server) handleSelfUpdateApply(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	st, err := s.mgr.ApplySelfUpdate(ctx, s.version)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	restarting := s.onRestart != nil
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"restarting": restarting,
		"version":    st.LatestVersion,
		"selfUpdate": st,
	})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if s.onRestart != nil {
		go func() {
			time.Sleep(200 * time.Millisecond)
			s.onRestart()
		}()
	}
}

func isSubpathOrEqual(target, base string) bool {
	if base == "" {
		return false
	}
	t := filepath.Clean(target)
	b := filepath.Clean(base)
	if runtime.GOOS == "windows" {
		t = strings.ToLower(t)
		b = strings.ToLower(b)
	}
	if t == b {
		return true
	}
	return strings.HasPrefix(t, b+string(os.PathSeparator))
}

func openPathInOS(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer.exe", path)
	case "darwin":
		cmd = exec.Command("open", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	return cmd.Start()
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) handleGameQueueNew(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug     string `json:"slug"`
		Queue    bool   `json:"queue"`
		Relaunch bool   `json:"relaunch"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if err := s.mgr.QueueNewMod(ctx, req.Slug, req.Queue, req.Relaunch); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gameStatusPayload())
}

func validSiteSlug(s string) bool {
	if s == "" || len(s) > 120 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (s *Server) handleSiteMod(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	if !validSiteSlug(slug) {
		writeErr(w, http.StatusBadRequest, "invalid mod slug")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.mgr.LookupSiteMod(ctx, slug))
}

func (s *Server) handleGameOpenMod(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug string `json:"slug"`
	}
	_ = decodeJSON(r, &req) // body is optional (empty opens Discover news)
	slug := strings.TrimSpace(req.Slug)
	if slug != "" && !validSiteSlug(slug) {
		writeErr(w, http.StatusBadRequest, "invalid mod slug")
		return
	}
	s.mgr.GameHeartbeat()
	target := "http://" + r.Host + "/?view=discover"
	if slug != "" {
		target += "&mod=" + url.QueryEscape(slug)
	}
	if err := s.mgr.OpenUI(target); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": target})
}

func (s *Server) handleGameOpenUI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		View string `json:"view"`
	}
	_ = decodeJSON(r, &req)
	view := strings.ToLower(strings.TrimSpace(req.View))
	switch view {
	case "", "mods", "discover", "detected", "link", "logs", "settings":
	default:
		writeErr(w, http.StatusBadRequest, "invalid view")
		return
	}
	s.mgr.GameHeartbeat()
	target := "http://" + r.Host + "/"
	if view != "" {
		target += "?view=" + url.QueryEscape(view)
	}
	if err := s.mgr.OpenUI(target); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": target})
}

func (s *Server) handleSiteDismiss(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.DismissSiteNews(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"site": s.mgr.SiteNews()})
}

func (s *Server) handleSuggestRepoMap(w http.ResponseWriter, r *http.Request) {
	var req manager.RepoMapSuggestionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	msg, err := s.mgr.SubmitRepoMapSuggestion(ctx, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": msg,
	})
}

func (s *Server) handleGameStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.gameStatusPayload())
}

func (s *Server) handleGameCheck(w http.ResponseWriter, r *http.Request) {
	s.mgr.GameHeartbeat()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	s.mgr.CheckAll(ctx)
	writeJSON(w, http.StatusOK, s.gameStatusPayload())
}

func (s *Server) handleGameQueue(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs      []string `json:"ids"`
		All      bool     `json:"all"`
		Relaunch bool     `json:"relaunch"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	s.mgr.GameHeartbeat()
	if _, err := s.mgr.QueueUpdates(req.IDs, req.All, req.Relaunch); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gameStatusPayload())
}

func (s *Server) handleGameQueueWatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FileName string `json:"fileName"`
		All      bool   `json:"all"`
		Queue    bool   `json:"queue"`
		Relaunch bool   `json:"relaunch"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.GameHeartbeat()
	if err := s.mgr.QueueWatchZip(req.FileName, req.All, req.Queue, req.Relaunch); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.gameStatusPayload())
}

func (s *Server) handleGameHeartbeat(w http.ResponseWriter, r *http.Request) {
	s.mgr.GameHeartbeat()
	writeJSON(w, http.StatusOK, s.gameStatusPayload())
}

func (s *Server) handleGameExit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Relaunch *bool `json:"relaunch"`
	}
	_ = decodeJSON(r, &req) // body is optional
	s.mgr.GameExiting(req.Relaunch)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) gameStatusPayload() map[string]any {
	st := s.mgr.GameStatus()
	return map[string]any{
		"switchyardVersion": s.version,
		"tracked":           s.countCheckable(),
		"updates":           st.Updates,
		"queued":            st.Queued,
		"queuedWatch":       st.QueuedWatch,
		"relaunch":          st.Relaunch,
		"lastResult":        st.LastResult,
		"lastResultAt":      st.LastResultAt,
		"site":              s.mgr.SiteNews(),
		"watch":             s.mgr.WatchStatus(),
		"selfUpdate":        s.mgr.SelfUpdateStatus(s.version),
	}
}

// countCheckable counts mods linked to a repository (the ones Switchyard can check).
func (s *Server) countCheckable() int {
	n := 0
	for _, m := range s.mgr.Store().ListMods() {
		if strings.TrimSpace(m.RepoURL) != "" {
			n++
		}
	}
	return n
}
