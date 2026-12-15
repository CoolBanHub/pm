package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/CoolBanHub/pm/internal/config"
	"github.com/CoolBanHub/pm/internal/control"
	"github.com/CoolBanHub/pm/internal/supervisor"
	webui "github.com/CoolBanHub/pm/internal/web"
)

var version = "dev"

// llmsText is the AI-readable usage/configuration guide printed by
// `pm llms.txt`. It works offline and needs no running daemon.
//
//go:embed llms.txt
var llmsText string

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pm:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	global := flag.NewFlagSet("pm", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	socket := global.String("socket", "", "Unix socket path")
	showVersion := global.Bool("v", false, "print version and exit")
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(os.Stdout)
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	args = global.Args()
	if len(args) == 0 {
		usage(os.Stdout)
		return nil
	}

	command := args[0]
	args = args[1:]
	switch command {
	case "daemon", "up":
		return daemonCommand(args)
	case "systemd":
		return systemdCommand(args)
	case "update":
		return updateCommand(args)
	case "import-supervisor":
		return importSupervisorCommand(args)
	case "check":
		return checkCommand(args)
	case "status", "start", "stop", "restart", "reset-restarts", "pause", "resume", "disable", "enable":
		resolvedSocket, err := resolveControlSocket(*socket)
		if err != nil {
			return err
		}
		return controlCommand(resolvedSocket, command, args)
	case "reload", "shutdown", "down":
		if len(args) != 0 {
			return fmt.Errorf("%s does not accept arguments", command)
		}
		resolvedSocket, err := resolveControlSocket(*socket)
		if err != nil {
			return err
		}
		if command == "down" {
			command = "shutdown"
		}
		return controlCommand(resolvedSocket, command, nil)
	case "list":
		resolvedSocket, err := resolveControlSocket(*socket)
		if err != nil {
			return err
		}
		return listCommand(resolvedSocket, args)
	case "logs":
		resolvedSocket, err := resolveControlSocket(*socket)
		if err != nil {
			return err
		}
		return logsCommand(resolvedSocket, args)
	case "version":
		fmt.Println(version)
		return nil
	case "llms.txt", "llms":
		fmt.Print(llmsText)
		return nil
	case "help":
		usage(os.Stdout)
		return nil
	default:
		usage(os.Stderr)
		return fmt.Errorf("unknown command %q", command)
	}
}

func daemonCommand(args []string) error {
	flags := flag.NewFlagSet("daemon", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath(), "configuration file")
	detach := flags.Bool("d", false, "run in the background")
	legacyDetach := flags.Bool("detach", false, "deprecated alias for -d")
	child := flags.Bool("child", false, "internal detached child marker")
	optionalConfig := flags.Bool("config-optional", false, "internal optional config marker")
	daemonLog := flags.String("log", "", "detached daemon log")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("daemon does not accept positional arguments")
	}
	absoluteConfig, err := filepath.Abs(*configPath)
	if err != nil {
		return err
	}
	configExplicit := flagWasSet(flags, "config") && !*optionalConfig
	if !configExplicit {
		// First run: materialize ~/.pm/pm.yaml so the default configuration is
		// visible and editable. Failure is non-fatal; we fall back to built-in
		// defaults via LoadOrDefault below.
		if err := config.SeedDefaultConfig(absoluteConfig); err != nil {
			log.Printf("seed default config: %v", err)
		}
	}
	cfg, err := loadDaemonConfig(absoluteConfig, !configExplicit)
	if err != nil {
		return err
	}
	config.ResolvePaths(&cfg, absoluteConfig)
	if (*detach || *legacyDetach) && !*child {
		return detachDaemon(absoluteConfig, cfg, *daemonLog, !configExplicit)
	}
	return serveDaemon(absoluteConfig, cfg)
}

// defaultConfigPath returns the single implicit configuration location.
// Project-local configurations must be selected explicitly with -config.
func defaultConfigPath() string {
	return config.DefaultConfigPath()
}

func loadDaemonConfig(path string, optional bool) (config.Config, error) {
	if optional {
		return config.LoadOrDefault(path)
	}
	return config.Load(path)
}

func flagWasSet(flags *flag.FlagSet, name string) bool {
	found := false
	flags.Visit(func(item *flag.Flag) {
		if item.Name == name {
			found = true
		}
	})
	return found
}

// checkCommand validates a configuration file (including its include drop-ins)
// without starting anything. It mirrors the daemon's load path: a missing file
// at the implicit default location means built-in defaults, which are valid.
func checkCommand(args []string) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath(), "configuration file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("check does not accept positional arguments")
	}
	absolute, err := filepath.Abs(*configPath)
	if err != nil {
		return err
	}
	cfg, err := config.LoadOrDefault(absolute)
	if err != nil {
		return fmt.Errorf("configuration invalid: %w", err)
	}
	config.ResolvePaths(&cfg, absolute)
	if len(cfg.Programs) == 0 {
		fmt.Printf("configuration OK: %s (no programs)\n", absolute)
		return nil
	}
	programs := append([]config.Program(nil), cfg.Programs...)
	sort.Slice(programs, func(i, j int) bool {
		if programs[i].Priority != programs[j].Priority {
			return programs[i].Priority < programs[j].Priority
		}
		return programs[i].Name < programs[j].Name
	})
	rows := [][]string{{"NAME", "GROUP", "PRIORITY", "AUTOSTART", "RESTART", "SOURCE"}}
	for _, program := range programs {
		autostart := "no"
		if program.Autostart {
			autostart = "yes"
		}
		source := "main"
		if program.Source != "" && program.Source != absolute {
			source = program.Source
		}
		rows = append(rows, []string{program.Name, program.Group, strconv.Itoa(program.Priority), autostart, program.Restart, source})
	}
	fmt.Printf("configuration OK: %s (%d programs, listed by startup priority)\n", absolute, len(programs))
	fmt.Print(renderTable(rows))
	return nil
}

func resolveControlSocket(explicit string) (string, error) {
	return resolveControlSocketAt(explicit, os.Getenv("PM_SOCKET"), defaultConfigPath())
}

func resolveControlSocketAt(explicit, environment, configPath string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if environment != "" {
		return environment, nil
	}
	cfg, err := config.Load(configPath)
	if err == nil {
		config.ResolvePaths(&cfg, configPath)
		return cfg.Socket, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return config.DefaultSocketPath(), nil
}

func serveDaemon(configPath string, cfg config.Config) error {
	logger := log.New(os.Stderr, "pm: ", log.LstdFlags)
	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	events, err := supervisor.NewEventStore(filepath.Join(cfg.StateDir, "events.jsonl"), cfg.EventHistory)
	if err != nil {
		return err
	}
	defer events.Close()
	states, err := supervisor.NewProgramStateStore(filepath.Join(cfg.StateDir, supervisor.ProgramStateFile))
	if err != nil {
		return err
	}
	manager := supervisor.NewWithState(cfg.Programs, events, states)
	// Earlier versions cached the sizes of working directories in these files.
	for _, name := range []string{"disk.db", "disk.db-wal", "disk.db-shm"} {
		_ = os.Remove(filepath.Join(cfg.StateDir, name))
	}
	for _, err := range manager.Autostart() {
		logger.Printf("autostart: %v", err)
	}
	server := control.NewServer(cfg, configPath, manager, cancel, logger)
	type serviceResult struct {
		name string
		err  error
	}
	results := make(chan serviceResult, 2)
	serviceCount := 1
	go func() { results <- serviceResult{name: "control", err: server.Serve(ctx)} }()
	if cfg.Web.Enabled {
		webServer := webui.NewServer(cfg.Web.Listen, cfg.Web.Username, cfg.Web.Password, server, logger)
		serviceCount++
		go func() { results <- serviceResult{name: "web", err: webServer.Serve(ctx)} }()
	}
	logger.Printf("control socket listening on %s", cfg.Socket)

	var serviceErrs []error
	select {
	case result := <-results:
		serviceCount--
		if result.err != nil {
			serviceErrs = append(serviceErrs, fmt.Errorf("%s service: %w", result.name, result.err))
		}
		cancel()
	case <-ctx.Done():
		cancel()
	}
	for serviceCount > 0 {
		result := <-results
		serviceCount--
		if result.err != nil {
			serviceErrs = append(serviceErrs, fmt.Errorf("%s service: %w", result.name, result.err))
		}
	}
	logger.Printf("stopping managed programs")
	stopErr := server.Manager().StopAll()
	serviceErrs = append(serviceErrs, stopErr)
	return errors.Join(serviceErrs...)
}

func detachDaemon(configPath string, cfg config.Config, logPath string, optionalConfig bool) error {
	if connection, err := net.DialTimeout("unix", cfg.Socket, 200*time.Millisecond); err == nil {
		connection.Close()
		return fmt.Errorf("daemon is already listening on %s", cfg.Socket)
	}
	if logPath == "" {
		logPath = filepath.Join(filepath.Dir(configPath), "logs", "pm-daemon.log")
	}
	if !filepath.IsAbs(logPath) {
		logPath = filepath.Join(filepath.Dir(configPath), logPath)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	childArgs := []string{"daemon", "-config", configPath, "-child"}
	if optionalConfig {
		childArgs = append(childArgs, "-config-optional")
	}
	cmd := exec.Command(executable, childArgs...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	if err := cmd.Process.Release(); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		response, err := control.Call(cfg.Socket, control.Request{Action: "status"})
		if err == nil && response.OK && webReady(cfg.Web) {
			fmt.Printf("daemon started (pid %d, log %s)\n", pid, logPath)
			if cfg.Web.Enabled {
				fmt.Printf("web administration: http://%s\n", cfg.Web.Listen)
			}
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not become ready; check %s", logPath)
}

func webReady(cfg config.Web) bool {
	if !cfg.Enabled {
		return true
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return false
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	request, err := http.NewRequest(http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return false
	}
	client := http.Client{Timeout: 300 * time.Millisecond}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func controlCommand(socket, action string, names []string) error {
	if len(names) == 0 && action != "status" && action != "reload" && action != "shutdown" {
		return fmt.Errorf("%s requires a program name or all", action)
	}
	response, err := control.Call(socket, control.Request{Action: action, Names: names})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Message)
	}
	if action == "status" {
		printHostLine(response.Host, response.DiskUsed, response.DiskTotal)
		printStatuses(response.Processes)
	} else if response.Message != "" {
		fmt.Println(response.Message)
	}
	return nil
}

func listCommand(socket string, names []string) error {
	response, err := control.Call(socket, control.Request{Action: "status", Names: names})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Message)
	}
	printList(response.Processes)
	return nil
}

func printStatuses(statuses []supervisor.Status) {
	rows := [][]string{
		{"NAME", "GROUP", "STATE", "MODE", "PID", "TCP PORTS", "CPU", "MEMORY", "GPU", "CHILDREN", "DESCENDANTS", "GOROUTINES", "UPTIME", "STARTS", "PRIORITY", "EXIT", "DETAIL"},
	}
	for _, status := range statuses {
		pid, tcpPorts, cpu, memory, gpu, children, descendants, goroutines, exit := "-", "-", "-", "-", "-", "-", "-", "-", "-"
		mode := "enabled"
		if status.Disabled {
			mode = "disabled"
		} else if status.Paused {
			mode = "paused"
		} else if !status.Autostart {
			mode = "manual"
		}
		if status.PID != 0 {
			pid = strconv.Itoa(status.PID)
			tcpPorts = formatTCPPorts(status.TCPPorts)
			cpu = fmt.Sprintf("%.1f%%", status.CPU)
			memory = formatBytes(status.Memory)
			if status.GPUMemory != nil {
				gpu = formatBytes(*status.GPUMemory)
			}
			children = strconv.Itoa(status.Children)
			descendants = strconv.Itoa(status.Descendants)
			if status.Goroutines != nil {
				goroutines = strconv.Itoa(*status.Goroutines)
			}
		}
		if status.ExitCode != nil {
			exit = strconv.Itoa(*status.ExitCode)
		}
		detail := status.LastError
		if status.Restarts > 0 {
			if detail != "" {
				detail += "; "
			}
			detail += fmt.Sprintf("restarts=%d", status.Restarts)
		}
		rows = append(rows, []string{
			status.Name, status.Group, status.State, mode, pid, tcpPorts, cpu, memory, gpu, children, descendants, goroutines, valueOrDash(status.Uptime), strconv.Itoa(status.Starts), strconv.Itoa(status.Priority), exit, detail,
		})
	}
	fmt.Print(renderTable(rows))
}

// printHostLine prints a one-line summary of host resources (CPU cores, total
// memory, disk usage) above the process table so per-process CPU/memory numbers
// have a baseline to compare against.
func printHostLine(host *supervisor.HostInfo, diskUsed, diskTotal int64) {
	if host == nil {
		return
	}
	parts := []string{fmt.Sprintf("%d cores", host.CPUCount)}
	if host.TotalMemory > 0 {
		parts = append(parts, formatBytes(host.TotalMemory)+" memory")
	}
	if diskTotal > 0 {
		parts = append(parts, formatBytes(diskUsed)+"/"+formatBytes(diskTotal)+" disk")
	}
	if host.GPUTotalMemory > 0 {
		parts = append(parts, formatBytes(host.GPUTotalMemory)+" gpu memory")
	}
	fmt.Printf("host: %s\n", strings.Join(parts, ", "))
}

// printList renders a compact overview of managed processes. Unlike
// printStatuses it omits CPU, memory, restart and exit detail for a quick scan,
// and appends a DESCRIPTION column for at-a-glance notes.
func printList(statuses []supervisor.Status) {
	const descriptionWidth = 40
	rows := [][]string{
		{"NAME", "GROUP", "STATE", "PID", "TCP PORTS", "UPTIME", "DESCRIPTION"},
	}
	for _, status := range statuses {
		pid := "-"
		if status.PID != 0 {
			pid = strconv.Itoa(status.PID)
		}
		rows = append(rows, []string{
			status.Name, status.Group, status.State, pid, formatTCPPorts(status.TCPPorts), valueOrDash(status.Uptime), truncate(status.Description, descriptionWidth),
		})
	}
	fmt.Print(renderTable(rows))
}

func formatTCPPorts(ports []int) string {
	if len(ports) == 0 {
		return "-"
	}
	values := make([]string, len(ports))
	for i, port := range ports {
		values[i] = strconv.Itoa(port)
	}
	return strings.Join(values, ",")
}

func formatBytes(value int64) string {
	const (
		kib = int64(1024)
		mib = 1024 * kib
		gib = 1024 * mib
		tib = 1024 * gib
	)
	switch {
	case value >= tib:
		return fmt.Sprintf("%.1fTiB", float64(value)/float64(tib))
	case value >= gib:
		return fmt.Sprintf("%.1fGiB", float64(value)/float64(gib))
	case value >= mib:
		return fmt.Sprintf("%.1fMiB", float64(value)/float64(mib))
	case value >= kib:
		return fmt.Sprintf("%.1fKiB", float64(value)/float64(kib))
	default:
		return fmt.Sprintf("%dB", value)
	}
}

func logsCommand(socket string, args []string) error {
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	lines := flags.Int("n", 100, "number of lines")
	follow := flags.Bool("f", false, "follow log output")
	useStderr := flags.Bool("stderr", false, "show stderr log")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("logs requires exactly one program name")
	}
	if *lines < 0 {
		return errors.New("line count cannot be negative")
	}
	response, err := control.Call(socket, control.Request{Action: "status", Names: []string{flags.Arg(0)}})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Message)
	}
	path := response.Processes[0].StdoutLog
	if *useStderr {
		path = response.Processes[0].StderrLog
	}
	if path == "" {
		return errors.New("the selected log file is not configured")
	}
	return showLog(path, *lines, *follow)
}

func showLog(path string, lines int, follow bool) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	content, err := readLastLines(file, lines)
	if err != nil {
		return err
	}
	if len(content) > 0 {
		fmt.Println(string(content))
	}
	if !follow {
		return nil
	}
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	reader := bufio.NewReader(file)
	for {
		line, readErr := reader.ReadString('\n')
		if line != "" {
			fmt.Print(line)
		}
		if readErr == nil {
			continue
		}
		if !errors.Is(readErr, io.EOF) {
			return readErr
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func readLastLines(file *os.File, lines int) ([]byte, error) {
	if lines == 0 {
		return nil, nil
	}
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	offset := info.Size()
	data := make([]byte, 0, 4096)
	for offset > 0 && bytes.Count(data, []byte{'\n'}) <= lines {
		chunkSize := int64(4096)
		if offset < chunkSize {
			chunkSize = offset
		}
		offset -= chunkSize
		chunk := make([]byte, chunkSize)
		if _, err := file.ReadAt(chunk, offset); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		data = append(chunk, data...)
	}
	data = bytes.TrimSuffix(data, []byte{'\n'})
	parts := bytes.Split(data, []byte{'\n'})
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return bytes.Join(parts, []byte{'\n'}), nil
}

func valueOrDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func usage(writer io.Writer) {
	fmt.Fprintln(writer, `Usage:
  pm [-socket PATH] daemon [-config FILE] [-d] [-log FILE]
  pm [-socket PATH] up [-config FILE] [-d] [-log FILE]
  pm systemd [-config FILE]
  pm update
  pm check [-config FILE]
  pm import-supervisor SRC [-out DIR] [-force]
  pm [-socket PATH] status [NAME...]
  pm [-socket PATH] list [NAME...]
  pm [-socket PATH] start|stop|restart NAME|GROUP|all
  pm [-socket PATH] reset-restarts NAME|GROUP|all
  pm [-socket PATH] pause|resume|disable|enable NAME|GROUP|all
  pm [-socket PATH] reload|shutdown|down
  pm [-socket PATH] logs [-n LINES] [-f] [-stderr] NAME
  pm llms.txt
  pm version | pm -v
  pm help | pm -h | pm --help
Groups are addressed as group:NAME or NAME:*.`)
}
