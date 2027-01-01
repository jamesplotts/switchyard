package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"switchyard/internal/appinstall"
	"switchyard/internal/config"
	"switchyard/internal/manager"
	"switchyard/internal/modinfo"
	"switchyard/internal/procutil"
	"switchyard/internal/server"
)

var version = "0.7.13"

func main() {
	manager.CleanupOldSelfUpdate()

	// Capture executable path at startup before any self-update renames or unlinks
	// the running binary (otherwise /proc/self/exe on Linux becomes "<path>.old (deleted)"
	// and GetModuleFileName on Windows becomes "<path>.old").
	selfExePath := currentExecutablePath()

	portFlag := flag.Int("port", 17420, "Localhost HTTP port (0 = auto)")
	noBrowser := flag.Bool("no-browser", false, "Do not automatically open the UI in your browser")
	modsDirFlag := flag.String("mods-dir", "", "Override Railroader Mods directory path")
	dataDirFlag := flag.String("data-dir", "", "Override Switchyard config/staging directory")
	cliCheck := flag.Bool("check", false, "Headless CLI: check all registered mod repos for updates and exit")
	cliUpdateAll := flag.Bool("update-all", false, "Headless CLI: check and install all available mod updates and exit")
	cliAdd := flag.String("add", "", "Headless CLI: register a Git repository URL (and exit)")
	cliInstall := flag.Bool("install", false, "Used with --add: install immediately after registering")
	installApp := flag.Bool("install-app", false, "Install Switchyard binary + App Menu & Desktop shortcut and exit")
	uninstallApp := flag.Bool("uninstall-app", false, "Remove Switchyard App Menu & Desktop shortcuts and exit")
	noDesktop := flag.Bool("no-desktop", false, "Used with --install-app: skip creating a Desktop icon")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("Switchyard %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
		return
	}

	if *installApp {
		st, err := appinstall.Install(!*noDesktop)
		if err != nil {
			fmt.Fprintf(os.Stderr, "switchyard: shortcut install failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("Switchyard installed!")
		if st.InstalledBinary != "" {
			fmt.Printf("  Binary:   %s\n", st.InstalledBinary)
		}
		if st.MenuShortcut != "" {
			fmt.Printf("  App Menu: %s\n", st.MenuShortcut)
		}
		if st.DesktopShortcut != "" {
			fmt.Printf("  Desktop:  %s\n", st.DesktopShortcut)
		}
		return
	}

	if *uninstallApp {
		if _, err := appinstall.Uninstall(); err != nil {
			fmt.Fprintf(os.Stderr, "switchyard: uninstall failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("Removed Switchyard App Menu & Desktop shortcuts.")
		return
	}

	// Check for a switchyard:// URI argument (from browser protocol handler).
	initialPath := ""
	for _, arg := range flag.Args() {
		if p := parseSwitchyardURI(arg); p != "" {
			initialPath = p
			break
		}
	}

	resolvedDataDir := strings.TrimSpace(*dataDirFlag)
	if resolvedDataDir == "" {
		resolvedDataDir = config.DefaultDataDir()
	}

	// Headless CLI commands: if Switchyard is already running, forward over localhost
	// so the live daemon updates its in-memory state, saves cleanly, and notifies the UI.
	if *cliAdd != "" {
		if runningURL, _ := findRunningSwitchyard(*portFlag, resolvedDataDir, *modsDirFlag); runningURL != "" {
			v, err := cliAddViaRunning(runningURL, *cliAdd, *cliInstall)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Registered %s (%s) — latest: %s, installed: %s\n",
				v.DisplayName, v.RepoDisplayPath, emptyDash(v.LatestVersion), emptyDash(v.InstalledVersion))
			return
		}
	}

	if *cliCheck || *cliUpdateAll {
		if runningURL, _ := findRunningSwitchyard(*portFlag, resolvedDataDir, *modsDirFlag); runningURL != "" {
			if err := cliCheckAndUpdateViaRunning(runningURL, *cliUpdateAll); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	// Interactive (or switchyard:// URI) launch: enforce single-instance per data directory.
	// If an older Switchyard is running in the background, cleanly shut it down and take over;
	// if the same or newer version is already running, open its browser tab and exit.
	isServerMode := *cliAdd == "" && !*cliCheck && !*cliUpdateAll
	var instanceLock *procutil.InstanceLock
	if isServerMode {
		if existingURL, existingVer := findRunningSwitchyard(*portFlag, resolvedDataDir, *modsDirFlag); existingURL != "" {
			if existingVer != "" && modinfo.CompareVersions(existingVer, version) < 0 {
				fmt.Printf("Replacing older running Switchyard v%s at %s with v%s...\n", existingVer, existingURL, version)
				requestShutdownAndWait(existingURL, 4*time.Second)
			} else {
				target := existingURL + initialPath
				if !*noBrowser {
					_ = openBrowser(target)
				}
				fmt.Printf("Switchyard is already running at %s\n", existingURL)
				return
			}
		}

		// Acquire OS-enforced exclusive lock in dataDir so two Switchyard processes can never
		// run simultaneously against the same state.json.
		lockPath := filepath.Join(resolvedDataDir, "instance.lock")
		var lockErr error
		for i := 0; i < 20; i++ {
			instanceLock, lockErr = procutil.AcquireInstanceLock(lockPath)
			if lockErr == nil {
				break
			}
			if !errors.Is(lockErr, procutil.ErrAlreadyLocked) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if errors.Is(lockErr, procutil.ErrAlreadyLocked) {
			if existingURL, _ := findRunningSwitchyard(*portFlag, resolvedDataDir, *modsDirFlag); existingURL != "" {
				if !*noBrowser {
					_ = openBrowser(existingURL + initialPath)
				}
				fmt.Printf("Switchyard is already running at %s\n", existingURL)
				return
			}
			fmt.Fprintf(os.Stderr, "switchyard: another Switchyard instance is already running for %s\n", resolvedDataDir)
			return
		}
		defer func() {
			if instanceLock != nil {
				instanceLock.Release()
			}
		}()
	}

	store, err := config.OpenStore(resolvedDataDir, *modsDirFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "switchyard: failed to initialize store: %v\n", err)
		os.Exit(1)
	}
	mgr := manager.New(store)

	// Headless CLI commands (when Switchyard is not currently running).
	if *cliAdd != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		v, err := mgr.RegisterMod(ctx, manager.RegisterRequest{
			RepoURL:    *cliAdd,
			InstallNow: *cliInstall,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Registered %s (%s) — latest: %s, installed: %s\n",
			v.DisplayName, v.RepoDisplayPath, emptyDash(v.LatestVersion), emptyDash(v.InstalledVersion))
		return
	}

	if *cliCheck || *cliUpdateAll {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		views := mgr.CheckAll(ctx)
		printModTable(views)
		if news := mgr.SiteNews(); len(news.NewMods) > 0 {
			fmt.Printf("\nNew on railroadermods.com since the last check:\n")
			for _, m := range news.NewMods {
				fmt.Printf("  %s  %s\n", m.Title, m.URL)
			}
		}
		if *cliUpdateAll {
			res := mgr.UpdateAll(ctx)
			fmt.Printf("\nUpdated: %d, Skipped (pinned): %d, Failed: %d\n", res.Updated, len(res.SkippedPinned), res.Failed)
			for _, name := range res.SkippedPinned {
				fmt.Printf("  skipped (pinned by another mod): %s\n", name)
			}
			for _, e := range res.Errors {
				fmt.Fprintf(os.Stderr, "  error: %s\n", e)
			}
			if res.Failed > 0 {
				os.Exit(1)
			}
		}
		return
	}

	// Start local HTTP server (if Switchyard is already running on the target port, just reopen the browser tab).
	addr := fmt.Sprintf("127.0.0.1:%d", *portFlag)
	ln, err := net.Listen("tcp", addr)
	if err != nil && *portFlag != 0 {
		existingURL := "http://" + addr
		if isSwitchyardRunning(existingURL) {
			if !*noBrowser {
				_ = openBrowser(existingURL + initialPath)
			}
			fmt.Printf("Switchyard is already running at %s\n", existingURL)
			return
		}
		// Briefly retry in case a previous instance is still finishing a self-update shutdown.
		for i := 0; i < 12 && err != nil; i++ {
			time.Sleep(150 * time.Millisecond)
			ln, err = net.Listen("tcp", addr)
		}
		if err != nil {
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "switchyard: failed to bind local HTTP server: %v\n", err)
		os.Exit(1)
	}

	appinstall.EnsureProtocolHandler()

	actualPort := ln.Addr().(*net.TCPAddr).Port
	baseURL := "http://" + ln.Addr().String()
	quitCh := make(chan struct{}, 1)
	restartCh := make(chan struct{}, 1)
	triggerQuit := func() {
		select {
		case quitCh <- struct{}{}:
		default:
		}
	}
	triggerRestart := func() {
		select {
		case restartCh <- struct{}{}:
		default:
		}
	}

	handler := server.New(mgr, version, triggerQuit)
	handler.SetOnRestart(triggerRestart)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "switchyard: server error: %v\n", err)
			triggerQuit()
		}
	}()

	linkCtx, stopLink := context.WithCancel(context.Background())
	defer stopLink()
	mgr.StartGameLink(linkCtx, openBrowser, desktopNotify)
	mgr.StartWatchFolder(linkCtx)
	mgr.StartSelfUpdateCheck(linkCtx, version)
	mgr.StartSiteCatalogWarmup(linkCtx)
	portFile := writePortFile(store.Settings().ModsDir, actualPort)
	instanceFile := writeInstanceFile(store.DataDir(), actualPort)
	removeRuntimeFiles := func() {
		if portFile != "" {
			_ = os.Remove(portFile)
			portFile = ""
		}
		if instanceFile != "" {
			_ = os.Remove(instanceFile)
			instanceFile = ""
		}
	}
	defer removeRuntimeFiles()

	fmt.Printf("Switchyard v%s running at %s\n", version, baseURL)
	fmt.Printf("Railroader Mods Dir: %s\n", emptyDash(store.Settings().ModsDir))
	fmt.Println("Press Ctrl+C (or click Quit Switchyard in the UI) to stop.")

	if !*noBrowser {
		_ = openBrowser(baseURL + initialPath)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	shouldRestart := false
	select {
	case <-sigCh:
	case <-quitCh:
	case <-restartCh:
		shouldRestart = true
	}

	stopLink()
	removeRuntimeFiles()

	// Short graceful drain, then force-close open SSE connections so the port
	// is released immediately before the updated binary binds it.
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_ = srv.Shutdown(ctx)
	_ = srv.Close()

	// Release single-instance lock before launching the updated replacement binary.
	if instanceLock != nil {
		instanceLock.Release()
		instanceLock = nil
	}

	if shouldRestart {
		if err := relaunchSelf(selfExePath, actualPort, *modsDirFlag, *dataDirFlag); err != nil {
			fmt.Fprintf(os.Stderr, "switchyard: updated binary installed, but automatic restart failed: %v\n", err)
		}
	}
}

func currentExecutablePath() string {
	exePath, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	return exePath
}

func relaunchSelf(exePath string, port int, modsDir, dataDir string) error {
	if strings.TrimSpace(exePath) == "" {
		exePath = currentExecutablePath()
	}
	if strings.TrimSpace(exePath) == "" {
		return fmt.Errorf("cannot locate Switchyard executable")
	}
	args := []string{"--no-browser", fmt.Sprintf("--port=%d", port)}
	if strings.TrimSpace(modsDir) != "" {
		args = append(args, "--mods-dir", modsDir)
	}
	if strings.TrimSpace(dataDir) != "" {
		args = append(args, "--data-dir", dataDir)
	}
	cmd := exec.Command(exePath, args...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	procutil.Detach(cmd)
	return cmd.Start()
}

func printModTable(views []manager.ModView) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "MOD\tREPO\tINSTALLED\tLATEST\tSTATUS")
	for _, v := range views {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			v.DisplayName,
			v.RepoDisplayPath,
			emptyDash(v.InstalledVersion),
			emptyDash(v.LatestVersion),
			v.Status,
		)
	}
	_ = tw.Flush()
}

func emptyDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func isSwitchyardRunning(baseURL string) bool {
	ok, _ := runningSwitchyardInfo(baseURL)
	return ok
}

// runningSwitchyardInfo probes baseURL and returns (true, version) if a live Switchyard
// instance is responding there. Prefers lightweight /api/health (zero disk I/O), falling
// back to /api/bootstrap for older Switchyard versions.
func runningSwitchyardInfo(baseURL string) (bool, string) {
	c := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := c.Get(baseURL + "/api/health")
	if err == nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			var h struct {
				App     string `json:"app"`
				Version string `json:"version"`
			}
			if json.Unmarshal(body, &h) == nil && h.App == "switchyard" {
				return true, strings.TrimSpace(h.Version)
			}
		}
		if resp.StatusCode != http.StatusNotFound {
			return false, ""
		}
	}

	cLegacy := &http.Client{Timeout: 2500 * time.Millisecond}
	resp, err = cLegacy.Get(baseURL + "/api/bootstrap")
	if err != nil {
		return false, ""
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, ""
	}
	var b struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(body, &b)
	return true, strings.TrimSpace(b.Version)
}

func requestShutdownAndWait(baseURL string, maxWait time.Duration) {
	_, _, _ = doRunningAPI("POST", baseURL+"/api/shutdown", map[string]any{}, 2*time.Second)
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		if !isSwitchyardRunning(baseURL) {
			return
		}
	}
}

// findRunningSwitchyard checks <dataDir>/instance.json, the target port, and
// <Railroader>/switchyard.json to locate an already-running Switchyard instance on localhost.
func findRunningSwitchyard(portFlag int, dataDir, modsDir string) (string, string) {
	seen := map[int]bool{}
	var candidates []string
	addPort := func(p int) {
		if p <= 0 || p >= 65536 || seen[p] {
			return
		}
		seen[p] = true
		candidates = append(candidates, fmt.Sprintf("http://127.0.0.1:%d", p))
	}

	if dataDir != "" {
		addPort(readPortJSONFile(filepath.Join(dataDir, "instance.json")))
	}
	addPort(portFlag)
	addPort(readRunningPortFile(modsDir))

	for _, u := range candidates {
		if ok, ver := runningSwitchyardInfo(u); ok {
			return u, ver
		}
	}
	return "", ""
}

func readRunningPortFile(modsDir string) int {
	dir := strings.TrimSpace(modsDir)
	if dir == "" {
		dir = config.BestModsDir()
	}
	if dir == "" {
		return 0
	}
	return readPortJSONFile(filepath.Join(filepath.Dir(filepath.Clean(dir)), "switchyard.json"))
}

func readPortJSONFile(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var info struct {
		Port int `json:"port"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return 0
	}
	if info.Port <= 0 || info.Port >= 65536 {
		return 0
	}
	return info.Port
}

func writeInstanceFile(dataDir string, port int) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	path := filepath.Join(dataDir, "instance.json")
	body := fmt.Sprintf("{\"port\": %d, \"version\": %q, \"pid\": %d}\n", port, version, os.Getpid())
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return ""
	}
	return path
}

// parseSwitchyardURI converts a switchyard:// URI into a local web UI query path.
// Supported forms:
//   - switchyard://mod/<slug>
//   - switchyard://install?mod=<slug>&repo=<url>
//   - switchyard://discover
//   - switchyard://mods | settings | detected | link | logs
func parseSwitchyardURI(raw string) string {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(raw), "switchyard://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Host))
	pathPart := strings.Trim(u.Path, "/")
	q := u.Query()

	switch host {
	case "mod":
		slug := strings.TrimSpace(pathPart)
		if slug == "" {
			slug = strings.TrimSpace(q.Get("mod"))
		}
		if slug == "" {
			return "/?view=discover"
		}
		params := url.Values{}
		params.Set("view", "discover")
		params.Set("mod", slug)
		if repo := strings.TrimSpace(q.Get("repo")); repo != "" {
			params.Set("repo", repo)
		}
		return "/?" + params.Encode()
	case "install", "add":
		slug := strings.TrimSpace(q.Get("mod"))
		repo := strings.TrimSpace(q.Get("repo"))
		if slug != "" {
			params := url.Values{}
			params.Set("view", "discover")
			params.Set("mod", slug)
			if repo != "" {
				params.Set("repo", repo)
			}
			return "/?" + params.Encode()
		}
		if repo != "" {
			params := url.Values{}
			params.Set("view", "mods")
			params.Set("add", repo)
			return "/?" + params.Encode()
		}
		return "/?view=discover"
	case "mods", "discover", "detected", "link", "logs", "settings":
		return "/?view=" + host
	default:
		return ""
	}
}

func doRunningAPI(method, endpoint string, body any, timeout time.Duration) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, endpoint, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-Switchyard-Request", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := &http.Client{Timeout: timeout}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func apiErrorMessage(data []byte, status int) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &e) == nil && strings.TrimSpace(e.Error) != "" {
		return e.Error
	}
	if s := strings.TrimSpace(string(data)); s != "" {
		return s
	}
	return fmt.Sprintf("HTTP %d", status)
}

func cliAddViaRunning(baseURL, repoURL string, installNow bool) (*manager.ModView, error) {
	status, data, err := doRunningAPI("POST", baseURL+"/api/mods", manager.RegisterRequest{
		RepoURL:    repoURL,
		InstallNow: installNow,
	}, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	if status >= 200 && status < 300 {
		var v manager.ModView
		if err := json.Unmarshal(data, &v); err != nil {
			return nil, err
		}
		return &v, nil
	}
	errMsg := apiErrorMessage(data, status)
	// If already registered and --install was requested, install/update the existing entry.
	if installNow && strings.Contains(strings.ToLower(errMsg), "already registered") {
		listStatus, listData, listErr := doRunningAPI("GET", baseURL+"/api/mods", nil, 15*time.Second)
		if listErr == nil && listStatus == http.StatusOK {
			var listResp struct {
				Mods []manager.ModView `json:"mods"`
			}
			if json.Unmarshal(listData, &listResp) == nil {
				normWant := normCLIURL(repoURL)
				for _, m := range listResp.Mods {
					if normCLIURL(m.RepoURL) == normWant || normCLIURL(m.RepoCanonicalURL) == normWant {
						iStatus, iData, iErr := doRunningAPI("POST", baseURL+"/api/mods/"+url.PathEscape(m.ID)+"/install", map[string]any{}, 10*time.Minute)
						if iErr != nil {
							return nil, iErr
						}
						if iStatus < 200 || iStatus >= 300 {
							return nil, fmt.Errorf("%s", apiErrorMessage(iData, iStatus))
						}
						var v manager.ModView
						if err := json.Unmarshal(iData, &v); err != nil {
							return nil, err
						}
						return &v, nil
					}
				}
			}
		}
	}
	return nil, fmt.Errorf("%s", errMsg)
}

func normCLIURL(u string) string {
	u = strings.ToLower(strings.TrimSpace(u))
	u = strings.TrimSuffix(strings.TrimSuffix(u, "/"), ".git")
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return strings.TrimPrefix(u, "www.")
}

func cliCheckAndUpdateViaRunning(baseURL string, updateAll bool) error {
	status, data, err := doRunningAPI("POST", baseURL+"/api/mods/check-all", map[string]any{}, 5*time.Minute)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("%s", apiErrorMessage(data, status))
	}
	var checkResp struct {
		Mods []manager.ModView `json:"mods"`
		Site manager.SiteNews  `json:"site"`
	}
	if err := json.Unmarshal(data, &checkResp); err != nil {
		return err
	}
	printModTable(checkResp.Mods)
	if len(checkResp.Site.NewMods) > 0 {
		fmt.Printf("\nNew on railroadermods.com since the last check:\n")
		for _, m := range checkResp.Site.NewMods {
			fmt.Printf("  %s  %s\n", m.Title, m.URL)
		}
	}
	if !updateAll {
		return nil
	}
	uStatus, uData, err := doRunningAPI("POST", baseURL+"/api/mods/update-all", map[string]any{}, 20*time.Minute)
	if err != nil {
		return err
	}
	if uStatus < 200 || uStatus >= 300 {
		return fmt.Errorf("%s", apiErrorMessage(uData, uStatus))
	}
	var res struct {
		Updated       int      `json:"updated"`
		Failed        int      `json:"failed"`
		SkippedPinned []string `json:"skippedPinned"`
		Errors        []string `json:"errors"`
	}
	if err := json.Unmarshal(uData, &res); err != nil {
		return err
	}
	fmt.Printf("\nUpdated: %d, Skipped (pinned): %d, Failed: %d\n", res.Updated, len(res.SkippedPinned), res.Failed)
	for _, name := range res.SkippedPinned {
		fmt.Printf("  skipped (pinned by another mod): %s\n", name)
	}
	for _, e := range res.Errors {
		fmt.Fprintf(os.Stderr, "  error: %s\n", e)
	}
	if res.Failed > 0 {
		return fmt.Errorf("%d update(s) failed", res.Failed)
	}
	return nil
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

// writePortFile records where Switchyard is listening in
// <Railroader Documents>/switchyard.json (next to the Mods folder), so the
// in-game Switchyard Link mod can find it even when the default port is taken.
func writePortFile(modsDir string, port int) string {
	if strings.TrimSpace(modsDir) == "" {
		return ""
	}
	dir := filepath.Dir(filepath.Clean(modsDir))
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return ""
	}
	path := filepath.Join(dir, "switchyard.json")
	body := fmt.Sprintf("{\"port\": %d, \"version\": %q, \"pid\": %d}\n", port, version, os.Getpid())
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return ""
	}
	return path
}

// desktopNotify shows a desktop notification, best effort.
func desktopNotify(title, body string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		script := "[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null;" +
			"$t = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02);" +
			"$x = $t.GetElementsByTagName('text'); $x.Item(0).AppendChild($t.CreateTextNode($env:SY_TITLE)) > $null; $x.Item(1).AppendChild($t.CreateTextNode($env:SY_BODY)) > $null;" +
			"[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('Switchyard').Show([Windows.UI.Notifications.ToastNotification]::new($t))"
		cmd = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
		procutil.HideWindow(cmd)
		cmd.Env = append(os.Environ(), "SY_TITLE="+title, "SY_BODY="+body)
	case "darwin":
		cmd = exec.Command("osascript", "-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", title, body)
	default:
		cmd = exec.Command("notify-send", "--app-name=Switchyard", title, body)
	}
	return cmd.Start()
}
