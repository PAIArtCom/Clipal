package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/PAIArtCom/Clipal/internal/config"
	"github.com/PAIArtCom/Clipal/internal/service"
)

func runService(args []string) {
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		printServiceUsage(os.Stderr)
	}

	configDir := fs.String("config-dir", "", "Configuration directory (default: ~/.clipal)")
	binaryPath := fs.String("bin", "", "Path to clipal binary (default: current executable)")
	force := fs.Bool("force", false, "Reinstall/update the system service if it already exists")
	dryRun := fs.Bool("dry-run", false, "Print actions without executing them")
	raw := fs.Bool("raw", false, "Status only: print underlying service manager output")
	jsonOut := fs.Bool("json", false, "Status only: output status as JSON")
	timeout := fs.Duration("timeout", 30*time.Second, "Overall timeout for service manager commands")

	// macOS launchd (optional)
	stdoutPath := fs.String("stdout", "", "macOS: launchd StandardOutPath (optional)")
	stderrPath := fs.String("stderr", "", "macOS: launchd StandardErrorPath (optional)")

	if len(args) == 0 || (len(args) == 1 && isHelpToken(args[0])) {
		printServiceUsage(os.Stdout)
		return
	}

	actionArg, flagArgs, err := splitServiceArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "clipal service: %v\n", err)
		printServiceUsage(os.Stderr)
		os.Exit(2)
	}

	if err := fs.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printServiceUsage(os.Stdout)
			return
		}
		os.Exit(2)
	}

	action, err := service.ParseAction(actionArg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "clipal service: %v\n", err)
		printServiceUsage(os.Stderr)
		os.Exit(2)
	}

	if handled, elevateErr := maybeElevateService(append([]string{actionArg}, flagArgs...), action); handled {
		if elevateErr != nil {
			fmt.Fprintf(os.Stderr, "clipal service %s: %v\n", action, elevateErr)
			os.Exit(1)
		}
		return
	}

	cfgDir := *configDir
	if cfgDir == "" {
		cfgDir = config.GetConfigDir()
	}
	if action == service.ActionInstall || action == service.ActionStart || action == service.ActionRestart {
		if err := validateServiceConfig(cfgDir); err != nil {
			fmt.Fprintf(os.Stderr, "clipal service %s failed: %v\n", action, err)
			os.Exit(1)
		}
	}

	bin := *binaryPath
	if bin == "" {
		exe, exeErr := os.Executable()
		if exeErr != nil {
			fmt.Fprintf(os.Stderr, "clipal service: failed to determine executable path: %v\n", exeErr)
			os.Exit(1)
		}
		if resolved, resolvedErr := filepath.EvalSymlinks(exe); resolvedErr == nil {
			exe = resolved
		}
		bin = exe
	}

	mgr := service.DefaultManager()
	opts := service.Options{
		ConfigDir:  cfgDir,
		BinaryPath: bin,
		Force:      *force,
		DryRun:     *dryRun,
		StdoutPath: *stdoutPath,
		StderrPath: *stderrPath,
	}

	plan, err := mgr.Plan(action, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "clipal service %s failed: %v\n", action, err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	if action == service.ActionStatus && !opts.DryRun && !*raw {
		st, rawOut, stErr := service.GetStatus(ctx, opts)
		if stErr != nil {
			if rawOut != "" {
				fmt.Fprintln(os.Stderr, rawOut)
			}
			fmt.Fprintf(os.Stderr, "clipal service %s failed: %v\n", action, stErr)
			os.Exit(1)
		}

		if *jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(st); err != nil {
				fmt.Fprintf(os.Stderr, "clipal service %s failed: %v\n", action, err)
				os.Exit(1)
			}
			return
		}

		printServiceStatus(st)
		return
	}

	var prevPID int
	if !opts.DryRun && action == service.ActionRestart {
		if st, _, stErr := service.GetStatus(ctx, opts); stErr == nil && st.Running && st.PID > 0 {
			prevPID = st.PID
		}
	}

	out, err := service.ExecutePlan(ctx, plan, opts.DryRun)
	if err != nil {
		if out != "" {
			fmt.Fprint(os.Stderr, out)
		}
		fmt.Fprintf(os.Stderr, "clipal service %s failed: %v\n", action, err)
		os.Exit(1)
	}

	if out != "" {
		fmt.Fprint(os.Stdout, out)
	}

	// Installation/start commands are expected to leave a usable background
	// process behind. Do not report success while the manager has already
	// stopped it (for example because config validation or port binding failed).
	if !opts.DryRun && (action == service.ActionInstall || action == service.ActionStart || action == service.ActionRestart) {
		if err := waitForServiceReady(ctx, opts, prevPID); err != nil {
			fmt.Fprintf(os.Stderr, "clipal service %s failed: %v\n", action, err)
			os.Exit(1)
		}
	}
}

func validateServiceConfig(configDir string) error {
	cfg, err := config.Load(configDir)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	return nil
}

const (
	serviceReadyPollInterval  = 250 * time.Millisecond
	serviceReadyProbeTimeout  = 2 * time.Second
	serviceReadyDefaultBudget = 15 * time.Second
)

type serviceReadyDeps struct {
	getStatus    func(context.Context, service.Options) (service.Status, string, error)
	checkHealth  func(context.Context, []string) healthStatus
	pollInterval time.Duration
}

func waitForServiceReady(ctx context.Context, opts service.Options, prevPID int) error {
	cfg, err := config.Load(opts.ConfigDir)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}
	return waitForServiceReadyWithDeps(ctx, opts, healthCandidateURLs(cfg.Global.ListenAddr, cfg.Global.Port), prevPID, serviceReadyDeps{
		getStatus:    service.GetStatus,
		checkHealth:  checkHealth,
		pollInterval: serviceReadyPollInterval,
	})
}

func waitForServiceReadyWithDeps(ctx context.Context, opts service.Options, urls []string, prevPID int, deps serviceReadyDeps) error {
	checkCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithTimeout(ctx, serviceReadyDefaultBudget)
		defer cancel()
	}
	poll := deps.pollInterval
	if poll <= 0 {
		poll = serviceReadyPollInterval
	}

	var (
		hasStatus     bool
		lastStatus    service.Status
		lastStatusErr error
		hasHealth     bool
		lastHealth    healthStatus
	)

	for {
		st, _, err := deps.getStatus(checkCtx, opts)
		if err != nil {
			lastStatusErr = err
		} else {
			hasStatus = true
			lastStatus = st
			lastStatusErr = nil
			pidReplaced := prevPID <= 0 || (st.PID > 0 && st.PID != prevPID)
			if st.Running && pidReplaced {
				probeCtx, cancelProbe := context.WithTimeout(checkCtx, serviceReadyProbeTimeout)
				health := deps.checkHealth(probeCtx, urls)
				cancelProbe()
				hasHealth = true
				lastHealth = health
				if health.OK {
					return nil
				}
			}
		}

		timer := time.NewTimer(poll)
		select {
		case <-checkCtx.Done():
			timer.Stop()
			return formatServiceNotReadyError(opts, prevPID, hasStatus, lastStatus, lastStatusErr, hasHealth, lastHealth)
		case <-timer.C:
		}
	}
}

func formatServiceNotReadyError(
	opts service.Options,
	prevPID int,
	hasStatus bool,
	lastStatus service.Status,
	lastStatusErr error,
	hasHealth bool,
	lastHealth healthStatus,
) error {
	var details []string
	if hasStatus {
		details = append(details, fmt.Sprintf("running=%t", lastStatus.Running))
		if lastStatus.PID > 0 {
			if prevPID > 0 && lastStatus.PID == prevPID {
				details = append(details, fmt.Sprintf("pid=%d (unchanged)", lastStatus.PID))
			} else {
				details = append(details, fmt.Sprintf("pid=%d", lastStatus.PID))
			}
		}
		if s := strings.TrimSpace(lastStatus.LastExit); s != "" {
			details = append(details, "last_exit="+s)
		}
		if s := strings.TrimSpace(lastStatus.Detail); s != "" {
			details = append(details, "detail="+s)
		}
	} else if lastStatusErr != nil {
		details = append(details, "status_error="+lastStatusErr.Error())
	}
	if hasHealth && !lastHealth.OK {
		if lastHealth.Error != "" {
			details = append(details, fmt.Sprintf("health=%s: %s", lastHealth.URL, lastHealth.Error))
		} else if lastHealth.HTTPStatus > 0 {
			details = append(details, fmt.Sprintf("health=%s: HTTP %d", lastHealth.URL, lastHealth.HTTPStatus))
		}
	}
	if logPath := strings.TrimSpace(lastStatus.StderrPath); logPath != "" {
		details = append(details, "stderr="+logPath)
	} else if logPath := strings.TrimSpace(opts.StderrPath); logPath != "" {
		details = append(details, "stderr="+logPath)
	}

	if len(details) == 0 {
		return fmt.Errorf("service was started but is not healthy; check clipal service status and the service logs")
	}
	return fmt.Errorf("service did not become healthy before timeout (%s); check clipal service status and the service logs", strings.Join(details, ", "))
}

func printServiceUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: clipal service [flags] <install|uninstall|start|stop|restart|status>")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "examples:")
	fmt.Fprintln(w, "  clipal service install --config-dir ~/.clipal")
	fmt.Fprintln(w, "  clipal service restart")
	fmt.Fprintln(w, "  clipal service status")
	fmt.Fprintln(w, "  clipal service status --raw")
	fmt.Fprintln(w, "  clipal service status --json")
}

func isHelpToken(s string) bool {
	switch strings.TrimSpace(s) {
	case "help", "-h", "--help":
		return true
	default:
		return false
	}
}

func printServiceStatus(st service.Status) {
	installed := "no"
	if st.Installed {
		installed = "yes"
	}
	loaded := "no"
	if st.Loaded {
		loaded = "yes"
	}
	running := "no"
	if st.Running {
		running = "yes"
	}
	pid := ""
	if st.PID > 0 {
		pid = fmt.Sprintf(" (pid %d)", st.PID)
	}

	fmt.Fprintf(os.Stdout, "Service:   %s (%s)\n", st.Manager, st.Name)
	if strings.TrimSpace(st.Scope) != "" {
		fmt.Fprintf(os.Stdout, "Scope:     %s\n", st.Scope)
	}
	fmt.Fprintf(os.Stdout, "Installed: %s\n", installed)
	fmt.Fprintf(os.Stdout, "Loaded:    %s\n", loaded)
	fmt.Fprintf(os.Stdout, "Running:   %s%s\n", running, pid)
	if strings.TrimSpace(st.BinaryPath) != "" {
		fmt.Fprintf(os.Stdout, "Program:   %s\n", st.BinaryPath)
	}
	if strings.TrimSpace(st.ConfigDir) != "" {
		fmt.Fprintf(os.Stdout, "Config:    %s\n", st.ConfigDir)
	}
	if strings.TrimSpace(st.StdoutPath) != "" || strings.TrimSpace(st.StderrPath) != "" {
		fmt.Fprintf(os.Stdout, "Logs:      stdout=%s\n", orDash(st.StdoutPath))
		fmt.Fprintf(os.Stdout, "           stderr=%s\n", orDash(st.StderrPath))
	}
	if strings.TrimSpace(st.LastExit) != "" {
		fmt.Fprintf(os.Stdout, "Last exit: %s\n", st.LastExit)
	}
	if strings.TrimSpace(st.Detail) != "" {
		fmt.Fprintf(os.Stdout, "Detail:    %s\n", st.Detail)
	}
	fmt.Fprintln(os.Stdout, "")
	fmt.Fprintln(os.Stdout, "Hint:")
	fmt.Fprintln(os.Stdout, "  clipal service status --raw   (full manager output)")
}

// splitServiceArgs accepts both:
//
//	clipal service [flags] <action>
//	clipal service <action> [flags]
//
// It extracts the action token and returns a reordered slice containing only
// flag arguments (so flag.FlagSet can parse them reliably).
func splitServiceArgs(args []string) (action string, flagArgs []string, err error) {
	// Flags that require a following value (unless provided via -flag=value).
	needsValue := map[string]bool{
		"config-dir": true,
		"bin":        true,
		"timeout":    true,
		"stdout":     true,
		"stderr":     true,
	}

	var haveAction bool
	for i := 0; i < len(args); i++ {
		a := args[i]

		// Standard "--" terminator: everything after is treated as positional.
		if a == "--" {
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("missing action")
			}
			if haveAction {
				return "", nil, fmt.Errorf("unexpected argument %q", args[i+1])
			}
			action = args[i+1]
			haveAction = true
			// Any further positional args are not supported.
			if i+2 < len(args) {
				return "", nil, fmt.Errorf("unexpected argument %q", args[i+2])
			}
			break
		}

		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)

			name := strings.TrimLeft(a, "-")
			if name == "" {
				continue
			}
			// Handle -flag=value / --flag=value.
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
			}
			if needsValue[name] && !strings.Contains(a, "=") {
				// For value flags, consume the next arg as the value even if it begins with "-".
				if i+1 >= len(args) {
					return "", nil, fmt.Errorf("flag %s requires a value", a)
				}
				flagArgs = append(flagArgs, args[i+1])
				i++
			}
			continue
		}

		// Non-flag token -> action.
		if !haveAction {
			action = a
			haveAction = true
			continue
		}
		return "", nil, fmt.Errorf("unexpected argument %q", a)
	}

	if !haveAction {
		return "", nil, fmt.Errorf("missing action")
	}
	return action, flagArgs, nil
}
