package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/ourchive/ourchive/internal/agentcore"
	"github.com/ourchive/ourchive/internal/agentlog"
	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/compute"
	"github.com/ourchive/ourchive/internal/hostservice"
	"github.com/ourchive/ourchive/internal/ipc"
	"github.com/ourchive/ourchive/internal/prefs"
	"github.com/ourchive/ourchive/internal/service"
	"github.com/ourchive/ourchive/internal/updater"
	"github.com/ourchive/ourchive/pkg/protocol"
)

var knownHWEncoders = []string{
	"h264_nvenc", "hevc_nvenc", "av1_nvenc",
	"h264_amf", "hevc_amf", "av1_amf",
	"h264_qsv", "hevc_qsv", "av1_qsv",
	"h264_videotoolbox", "hevc_videotoolbox",
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(val string) error {
	if strings.TrimSpace(val) != "" {
		*m = append(*m, strings.TrimSpace(val))
	}
	return nil
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "version":
		fmt.Printf("ourchive-agent %s (%s/%s)\n", updater.Version, runtime.GOOS, runtime.GOARCH)
	case "probe":
		runProbe()
	case "list":
		runListHubs()
	case "enroll":
		runEnroll(os.Args[2:])
	case "pair":
		runPair(os.Args[2:])
	case "run":
		runDaemon(os.Args[2:])
	case "update":
		runUpdate(os.Args[2:])
	case "service":
		runService(os.Args[2:])
	case "logs":
		runLogs(os.Args[2:])
	case "status":
		runStatus(os.Args[2:])
	case "approve":
		runApprove(os.Args[2:])
	default:
		printUsage()
		os.Exit(1)
	}
}

type AgentGlobalSettings struct {
	AutoUpdate         bool   `json:"auto_update"`
	UpdateURL          string `json:"update_url,omitempty"`
	CheckIntervalHours int    `json:"check_interval_hours,omitempty"`
}

func globalSettingsPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".config", "ourchive", "agent-settings.json")
	}
	return filepath.Join(home, ".config", "ourchive", "agent-settings.json")
}

func loadGlobalSettings() AgentGlobalSettings {
	gs := AgentGlobalSettings{CheckIntervalHours: 6}
	data, err := os.ReadFile(globalSettingsPath())
	if err == nil {
		_ = json.Unmarshal(data, &gs)
		if gs.CheckIntervalHours <= 0 {
			gs.CheckIntervalHours = 6
		}
	}
	return gs
}

func saveGlobalSettings(gs AgentGlobalSettings) error {
	p := globalSettingsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(gs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

func runUpdate(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	checkOnly := fs.Bool("check", false, "Only check if an update is available")
	urlOverride := fs.String("url", "", "Manifest or GitHub Releases API URL")
	enableAuto := fs.Bool("enable-auto", false, "Opt into silent background auto-updates")
	disableAuto := fs.Bool("disable-auto", false, "Disable silent background auto-updates")
	_ = fs.Parse(args)

	gs := loadGlobalSettings()
	if strings.TrimSpace(*urlOverride) != "" {
		gs.UpdateURL = strings.TrimSpace(*urlOverride)
	}
	if *enableAuto {
		gs.AutoUpdate = true
		_ = saveGlobalSettings(gs)
		fmt.Printf("Silent auto-updates enabled (settings saved to %s)\n", globalSettingsPath())
	} else if *disableAuto {
		gs.AutoUpdate = false
		_ = saveGlobalSettings(gs)
		fmt.Printf("Silent auto-updates disabled (settings saved to %s)\n", globalSettingsPath())
	}

	if gs.UpdateURL == "" {
		log.Fatal("no update_url configured; pass --url https://api.github.com/repos/<owner>/<repo>/releases/latest")
	}
	if strings.TrimSpace(*urlOverride) != "" {
		_ = saveGlobalSettings(gs)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := updater.CheckForUpdate(ctx, gs.UpdateURL, updater.Version)
	if err != nil {
		log.Fatalf("update check failed: %v", err)
	}
	if !res.UpdateAvail {
		fmt.Printf("ourchive-agent is up to date (%s)\n", res.CurrentVersion)
		return
	}
	fmt.Printf("Update available: %s -> %s\n", res.CurrentVersion, res.LatestVersion)
	if *checkOnly {
		return
	}

	exePath, err := os.Executable()
	if err != nil {
		log.Fatalf("locate executable: %v", err)
	}
	if err := updater.ApplyUpdate(ctx, res.Asset, exePath); err != nil {
		log.Fatalf("apply update: %v", err)
	}
	fmt.Printf("Updated to %s. Restart ourchive-agent to run the new version.\n", res.LatestVersion)
}

func runService(args []string) {
	if len(args) < 1 {
		log.Fatal("usage: ourchive-agent service <install|uninstall>")
	}
	switch args[0] {
	case "install":
		exePath, err := os.Executable()
		if err != nil {
			log.Fatalf("locate executable: %v", err)
		}
		msg, err := service.Install(exePath)
		if err != nil {
			log.Fatalf("service install: %v", err)
		}
		fmt.Println(msg)
	case "uninstall":
		msg, err := service.Uninstall()
		if err != nil {
			log.Fatalf("service uninstall: %v", err)
		}
		fmt.Println(msg)
	default:
		log.Fatal("usage: ourchive-agent service <install|uninstall>")
	}
}

func runListHubs() {
	paths := agentcore.DiscoverHubConfigs()
	if len(paths) == 0 {
		fmt.Printf("No enrolled hubs found in %s\n", agentcore.HubsDir())
		return
	}
	fmt.Printf("Enrolled hubs (%s):\n", agentcore.HubsDir())
	for _, p := range paths {
		cfg, err := agentcore.LoadConfig(p)
		if err != nil {
			fmt.Printf("  - %s (invalid: %v)\n", filepath.Base(p), err)
			continue
		}
		fmt.Printf("  - %s -> %s (node: %s, mounts: %d)\n", filepath.Base(p), cfg.HubURL, cfg.DisplayName, len(cfg.Mounts))
	}
}

func runProbe() {
	hostname, _ := os.Hostname()
	manifest := protocol.NodeManifest{
		NodeID:      strings.ToLower(hostname),
		DisplayName: hostname,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Status:      protocol.NodeStatusOnline,
		Compute:     compute.ProbeCompute(),
		UpdatedAt:   time.Now().UTC(),
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(manifest)
}

func runEnroll(args []string) {
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	hubURL := fs.String("hub", "http://localhost:8080", "ourchive hub URL")
	token := fs.String("token", "", "One-time enrollment token from Contribution settings")
	name := fs.String("name", "", "Display name for this machine (defaults to hostname)")
	cfgPath := fs.String("config", "", "Path to save agent configuration (default: $HOME/.config/ourchive/hubs/<hub>.json)")
	readOnly := fs.Bool("read-only", false, "Never accept remote file uploads, mkdir, or deletes on this machine")
	var allowDirs multiFlag
	fs.Var(&allowDirs, "allow-dir", "Optional allowed base directory whitelist (repeatable)")
	_ = fs.Parse(args)

	if *token == "" {
		log.Fatal("--token is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := agentcore.Enroll(ctx, agentcore.EnrollOptions{
		HubURL:     *hubURL,
		Token:      *token,
		Name:       *name,
		ConfigPath: *cfgPath,
		ReadOnly:   *readOnly,
		AllowDirs:  allowDirs,
	})
	if err != nil {
		log.Fatalf("%v", err)
	}

	if res.Reconnected {
		fmt.Printf("Reconnected machine %q (node_id: %s); its shared folders and settings are kept\n", res.DisplayName, res.NodeID)
	} else {
		fmt.Printf("Enrolled machine %q (node_id: %s)\n", res.DisplayName, res.NodeID)
	}
	fmt.Printf("Config saved to %s\n", res.ConfigPath)
	fmt.Printf("Start the headless agent (connects to all enrolled hubs) with:\n  ourchive-agent run\n")
}

// runPair adds this computer to a hub as a paired server: it shows a code, the owner approves it
// in the Ourchive app, and no token or password is typed here.
func runPair(args []string) {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	hubURL := fs.String("hub", "", "ourchive hub address, e.g. https://archive.example.com")
	name := fs.String("name", "", "Name for this server (defaults to hostname)")
	cfgPath := fs.String("config", "", "Path to save agent configuration (default: $HOME/.config/ourchive/hubs/<hub>.json)")
	readOnly := fs.Bool("read-only", false, "Never accept remote file uploads, mkdir, or deletes on this machine")
	var allowDirs multiFlag
	fs.Var(&allowDirs, "allow-dir", "Optional allowed base directory whitelist (repeatable)")
	_ = fs.Parse(args)
	if *hubURL == "" {
		log.Fatal("--hub is required")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	res, err := agentcore.Pair(ctx, agentcore.PairOptions{
		HubURL:     *hubURL,
		Name:       *name,
		ConfigPath: *cfgPath,
		ReadOnly:   *readOnly,
		AllowDirs:  allowDirs,
		OnCode: func(code, fingerprint string, expires time.Time) {
			fmt.Printf("\nPairing code:  %s\n", code)
			fmt.Printf("Fingerprint:   %s\n\n", fingerprint)
			fmt.Println("In the ourchive app, open Contribution → Add a server and enter this code.")
			fmt.Println("Check that the app shows the same fingerprint before approving.")
			if !expires.IsZero() {
				fmt.Printf("The code works until %s. Waiting for approval (Ctrl+C to cancel)…\n", expires.Local().Format("15:04"))
			}
		},
	})
	if err != nil {
		log.Fatalf("%v", err)
	}
	if res.Linked {
		fmt.Printf("\nMoved machine %q (node_id: %s) onto key sign-in; its shared folders and settings stay\n", res.DisplayName, res.NodeID)
		fmt.Println("Removing it from your devices in the ourchive app now disconnects it. No restart needed.")
		return
	}
	if res.Reconnected {
		fmt.Printf("\nPaired again: machine %q (node_id: %s) keeps its shared folders and settings\n", res.DisplayName, res.NodeID)
	} else {
		fmt.Printf("\nPaired: added machine %q (node_id: %s)\n", res.DisplayName, res.NodeID)
	}
	fmt.Printf("Config saved to %s\n", res.ConfigPath)
	fmt.Printf("Start the headless agent with:\n  ourchive-agent run\n")
}

func runDaemon(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfgPath := fs.String("config", "", "Optional single config file (default: connect to all hubs in $HOME/.config/ourchive/hubs/)")
	forceReadOnly := fs.Bool("read-only", false, "Force read-only mode across all hubs (blocks all remote writes/deletes)")
	maxRetries := fs.Int("max-retries", 5, "Maximum consecutive failed connection attempts per hub before stopping (0 = unlimited)")
	logFile := fs.String("log-file", "", "Optional log file path (default: OS user logs folder)")
	_ = fs.Parse(args)

	logPath, closeLog, logErr := agentlog.Init(agentlog.Options{Path: *logFile, Name: "agent.log", Stderr: true})
	defer closeLog()
	if logErr != nil {
		log.Printf("warning: failed to initialize log file (%s): %v", logPath, logErr)
		logPath = ""
	} else {
		log.Printf("ourchive-agent %s starting (log file: %s)", updater.Version, logPath)
	}
	agentcore.EnableUsageFile(filepath.Join(agentcore.ConfigDir(), "usage.json"))
	agentcore.EnableHostHealthFiles(agentcore.HostHealthPaths())
	// The same preferences.toml as the app: hosts.upload_cap_mbps caps this machine across hubs,
	// and hosts.missing_grace is when removing a missing share is first offered.
	if ps, err := prefs.Open(prefs.DefaultPath(), log.Printf); err == nil {
		go ps.Watch(context.Background(), 5*time.Second, func(prefs.Preferences) {})
		agentcore.SetDeviceUploadCap(func() int { return ps.Get().UploadCap() })
		agentcore.SetMissingGrace(func() time.Duration { return ps.Get().Grace() })
	}

	var configPaths []string
	if strings.TrimSpace(*cfgPath) != "" {
		configPaths = []string{strings.TrimSpace(*cfgPath)}
	} else {
		configPaths = agentcore.DiscoverHubConfigs()
		if len(configPaths) == 0 {
			// Fallback to legacy ./agent.json if present.
			if _, err := os.Stat("agent.json"); err == nil {
				configPaths = []string{"agent.json"}
			}
		}
	}
	if len(configPaths) == 0 {
		log.Fatalf("no enrolled hubs found in %s (run `ourchive-agent enroll --hub <url> --token <tok>` first)", agentcore.HubsDir())
	}

	runner := agentcore.New(agentcore.Options{
		ConfigPaths:   configPaths,
		ForceReadOnly: *forceReadOnly,
		MaxRetries:    *maxRetries,
	})
	if len(runner.Hubs()) == 0 {
		log.Fatalf("no valid hub configurations found in %s", agentcore.HubsDir())
	}

	lock, err := agentcore.AcquireInstanceLockWait("ourchive-agent", 15*time.Second)
	if err != nil {
		log.Fatalf("%v; if the ourchive desktop app is running it already contributes this computer, so quit it or stop this service (`ourchive-agent service uninstall`)", err)
	}
	defer lock.Release()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The local service socket lets `ourchive-agent status` (and, later, the app window) talk to
	// this process. Contributing works without it.
	if l, err := ipc.Listen(ipc.DefaultSocketPath()); err != nil {
		log.Printf("warning: local service socket unavailable (%v); `ourchive-agent status` won't reach this process", err)
	} else {
		srv := ipc.NewServer("ourchive-agent", updater.Version)
		hostservice.Register(srv, runner, hostservice.Options{HubsDir: agentcore.HubsDir()})
		go func() {
			if err := srv.Serve(ctx, l); err != nil {
				log.Printf("local service socket stopped: %v", err)
			}
		}()
	}

	if exePath, err := os.Executable(); err == nil {
		updater.CleanupOldBinary(exePath)
		gs := loadGlobalSettings()
		if gs.AutoUpdate && gs.UpdateURL != "" {
			go runAutoUpdateLoop(ctx, exePath, gs, stop)
		}
	}

	runDone := make(chan struct{})
	go func() {
		_ = runner.Run(ctx)
		close(runDone)
	}()

	updates, unsubscribe := runner.Subscribe()
	defer unsubscribe()
	for {
		select {
		case <-runDone:
			log.Println("ourchive agent stopped")
			return
		case snap := <-updates:
			if agentstatus.Summarize(snap) != agentstatus.SummaryFailed {
				continue
			}
			log.Printf("ERROR: all enrolled hubs stopped after reaching max retries (%d)", *maxRetries)
			for _, h := range snap {
				if h.Rejected != "" {
					log.Printf("ERROR: %s; enroll this machine again with a token from the hub's Contribution page", h.LastError)
				}
			}
			if isInteractiveTerminal(os.Stdin) {
				if promptAfterFailure(logPath, os.Stdin, os.Stdout) {
					runner.RetryAll()
					continue
				}
			} else if logPath != "" {
				log.Printf("exiting after connection failures; inspect logs at %s", logPath)
			}
			stop()
			<-runDone
			os.Exit(1)
		}
	}
}

func runAutoUpdateLoop(ctx context.Context, exePath string, gs AgentGlobalSettings, stop context.CancelFunc) {
	interval := time.Duration(gs.CheckIntervalHours) * time.Hour
	if interval < time.Hour {
		interval = time.Hour
	}
	check := func() {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		res, err := updater.CheckForUpdate(cctx, gs.UpdateURL, updater.Version)
		if err != nil || !res.UpdateAvail {
			return
		}
		log.Printf("auto-update: downloading %s -> %s...", res.CurrentVersion, res.LatestVersion)
		if err := updater.ApplyUpdate(cctx, res.Asset, exePath); err != nil {
			log.Printf("auto-update failed: %v", err)
			return
		}
		log.Printf("auto-update: upgraded to %s; spawning updated agent and exiting...", res.LatestVersion)
		cmd := exec.Command(exePath, os.Args[1:]...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			log.Printf("auto-update restart failed: %v", err)
			return
		}
		stop()
	}

	// Quiet initial check 30s after boot, then periodic.
	select {
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second):
		check()
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}

func printUsage() {
	fmt.Println("Usage: ourchive-agent <version|probe|list|pair|enroll|run|status|approve|logs|update|service>")
}

// runApprove approves local folders for sharing with one hub. A hub can ask for any path, and
// this machine shares only folders approved here (or picked in its native picker). Without a
// path it lists the folders that hub asked for that are waiting for approval.
func runApprove(args []string) {
	fs := flag.NewFlagSet("approve", flag.ExitOnError)
	hub := fs.String("hub", "", "Hub address (as enrolled)")
	cfgFlag := fs.String("config", "", "Agent config file (instead of --hub)")
	_ = fs.Parse(args)
	cfgPath := *cfgFlag
	if cfgPath == "" {
		if strings.TrimSpace(*hub) == "" {
			fmt.Println("Usage: ourchive-agent approve --hub <url> [<folder or file>...]")
			os.Exit(1)
		}
		cfgPath = agentcore.DefaultHubConfigPath(strings.TrimSpace(*hub))
	}
	cfg, err := agentcore.LoadConfig(cfgPath)
	if err != nil {
		log.Fatalf("no enrolled hub at %s: %v", cfgPath, err)
	}
	if fs.NArg() == 0 {
		waiting := agentcore.WaitingApproval(cfgPath, cfg.Mounts)
		for _, m := range waiting {
			fmt.Printf("  waiting: %-24s %s\n", m.Name, m.LocalPath)
		}
		if len(waiting) == 0 {
			fmt.Printf("No folders from %s are waiting for approval.\n", cfg.HubURL)
		} else {
			fmt.Println("Approve one with: ourchive-agent approve --hub " + cfg.HubURL + " <path>")
		}
		folders, _, _ := agentcore.LoadApprovals(cfgPath)
		for _, f := range folders {
			fmt.Printf("  approved: %s\n", f)
		}
		return
	}
	for _, p := range fs.Args() {
		if _, err := os.Stat(p); err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		if err := agentcore.ApproveFolder(cfgPath, p); err != nil {
			log.Fatalf("approve %s: %v", p, err)
		}
		fmt.Printf("Approved %s for %s. A running agent picks it up within 10 seconds.\n", p, cfg.HubURL)
	}
}

// runStatus asks the running service (ourchive-agent run, or the desktop app) for its status.
func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "Print the raw status as JSON")
	socket := fs.String("socket", ipc.DefaultSocketPath(), "Service socket path")
	_ = fs.Parse(args)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := ipc.Dial(ctx, *socket)
	if err != nil {
		fmt.Println("No ourchive service is running for this user. Start `ourchive-agent run` or the desktop app.")
		os.Exit(1)
	}
	defer c.Close()
	var hello ipc.Hello
	if err := c.Call(ctx, "hello", nil, &hello); err != nil {
		log.Fatalf("service did not answer: %v", err)
	}
	var hubs []agentstatus.HubStatus
	if err := c.Call(ctx, "status", nil, &hubs); err != nil {
		log.Fatalf("status: %v", err)
	}
	if *asJSON {
		out, _ := json.MarshalIndent(map[string]any{"service": hello, "hubs": hubs}, "", "  ")
		fmt.Println(string(out))
		return
	}
	fmt.Printf("%s %s (pid %d)\n", hello.Service, hello.Version, hello.PID)
	if len(hubs) == 0 {
		fmt.Println("  not contributing to any hub")
		return
	}
	for _, h := range hubs {
		line := fmt.Sprintf("  %-32s %-10s %s", h.HubURL, h.State, h.DisplayName)
		if h.LastError != "" && h.State != agentstatus.StateConnected {
			line += "  (" + h.LastError + ")"
		}
		fmt.Println(line)
	}
}
