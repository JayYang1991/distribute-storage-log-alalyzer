package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"dist-log-analyzer/internal/agentcli"
)

func runProcCommand(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(out, "usage: agent-cli proc list|start|stop|restart|reload [NAME] [--config FILE] [--json]")
		return err
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]

	// Allow positional NAME either before or after flags.
	var nameArg string
	var flagArgs []string
	for i := 0; i < len(rest); i++ {
		tok := rest[i]
		if strings.HasPrefix(tok, "-") {
			flagArgs = append(flagArgs, tok)
			if (tok == "--config" || tok == "-config" || tok == "--name" || tok == "-name") && i+1 < len(rest) {
				flagArgs = append(flagArgs, rest[i+1])
				i++
			}
			continue
		}
		if nameArg == "" {
			nameArg = tok
		} else {
			flagArgs = append(flagArgs, tok)
		}
	}

	fs := flag.NewFlagSet("agent-cli proc "+action, flag.ContinueOnError)
	fs.SetOutput(out)
	configPath := fs.String("config", agentcli.DefaultConfigPath(), "local configuration file")
	nameFlag := fs.String("name", "", "managed process name")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	targetName := strings.TrimSpace(*nameFlag)
	if targetName == "" {
		targetName = strings.TrimSpace(nameArg)
	}

	var procs []agentcli.ManagedProcessStatus
	var err error
	switch action {
	case "list", "status":
		procs, err = agentcli.QueryProcs(*configPath)
	case "start", "stop", "restart":
		if targetName == "" {
			return fmt.Errorf("proc %s requires a process name", action)
		}
		procs, err = agentcli.ControlProc(*configPath, action, targetName)
	case "reload":
		procs, err = agentcli.ControlProc(*configPath, "reload", "")
	default:
		return fmt.Errorf("unknown proc action %q (expected: list | start | stop | restart | reload)", action)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		if procs == nil {
			procs = []agentcli.ManagedProcessStatus{}
		}
		return json.NewEncoder(out).Encode(procs)
	}
	printManagedProcesses(out, procs)
	return nil
}

func printManagedProcesses(out io.Writer, procs []agentcli.ManagedProcessStatus) {
	if len(procs) == 0 {
		fmt.Fprintln(out, "no managed processes configured")
		return
	}
	for _, p := range procs {
		line := fmt.Sprintf("%-24s state=%-8s enabled=%t pid=%d restarts=%d cmd=%s", p.Name, p.State, p.Enabled, p.PID, p.Restarts, p.Command)
		if p.LastError != "" {
			line += " error=" + p.LastError
		}
		fmt.Fprintln(out, line)
	}
}
