package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"dist-log-analyzer/internal/agentcli"
	"dist-log-analyzer/internal/chatbridge"
)

func runChatBridgeCommand(ctx context.Context, args []string, out io.Writer) error {
	return runChatBridgeWithIO(ctx, args, os.Stdin, out)
}

func runChatBridgeWithIO(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("agent-cli chat-bridge", flag.ContinueOnError)
	fs.SetOutput(out)
	configPath := fs.String("config", agentcli.DefaultConfigPath(), "local agent-cli configuration file")
	bridgeConfigPath := fs.String("bridge-config", "", "JSON chat-bridge config file (supports ${ENV_VAR})")
	managerURL := fs.String("manager-url", "", "Manager HTTP/HTTPS URL")
	gatewaySecret := fs.String("gateway-secret", "", "Chat gateway secret (or CHAT_GATEWAY_SECRET env)")
	adapterMode := fs.String("adapter-mode", "", "adapter mode: stdio | ws-json | console")
	adapterCmd := fs.String("adapter-cmd", "", "external adapter executable for stdio mode")
	var adapterArgs repeatedArgs
	fs.Var(&adapterArgs, "adapter-arg", "argument passed to external stdio adapter (repeatable)")
	channel := fs.String("channel", "", "logical chat channel name (default: internal)")
	stateFile := fs.String("state-file", "", "path to persist SSE last_seq cursor")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}

	bcfg := &chatbridge.BridgeConfig{}
	if strings.TrimSpace(*bridgeConfigPath) != "" {
		loaded, err := chatbridge.LoadBridgeConfig(*bridgeConfigPath)
		if err != nil {
			return err
		}
		bcfg = loaded
	}

	mgr := strings.TrimSpace(*managerURL)
	if mgr == "" {
		mgr = strings.TrimSpace(bcfg.ManagerURL)
	}
	if mgr == "" {
		if cfg, err := agentcli.LoadConfig(*configPath); err == nil {
			mgr = strings.TrimSpace(cfg.ManagerURL)
		}
	}
	secret := strings.TrimSpace(*gatewaySecret)
	if secret == "" {
		secret = strings.TrimSpace(bcfg.GatewaySecret)
	}
	if secret == "" {
		secret = strings.TrimSpace(os.Getenv("CHAT_GATEWAY_SECRET"))
	}
	ch := strings.TrimSpace(*channel)
	if ch == "" {
		ch = strings.TrimSpace(bcfg.Channel)
	}
	if ch == "" {
		ch = "internal"
	}
	sf := strings.TrimSpace(*stateFile)
	if sf == "" {
		sf = strings.TrimSpace(bcfg.StateFile)
	}
	if sf == "" && strings.TrimSpace(*configPath) != "" {
		sf = filepath.Join(filepath.Dir(*configPath), "chat-bridge-state.json")
	}

	mode := strings.ToLower(strings.TrimSpace(*adapterMode))
	if mode == "" {
		mode = bcfg.AdapterMode
	}
	cmdPath := strings.TrimSpace(*adapterCmd)
	if cmdPath == "" {
		cmdPath = bcfg.AdapterCmd
	}
	finalArgs := []string(adapterArgs)
	if len(finalArgs) == 0 && len(bcfg.AdapterArgs) > 0 {
		finalArgs = bcfg.AdapterArgs
	}
	if mode == "" {
		if cmdPath != "" {
			mode = "stdio"
		} else if bcfg.WSJSON != nil {
			mode = "ws-json"
		} else {
			mode = "console"
		}
	}

	var adapter chatbridge.Adapter
	switch mode {
	case "stdio":
		adapter = chatbridge.NewStdioAdapter(cmdPath, finalArgs)
	case "ws-json":
		if bcfg.WSJSON == nil {
			return fmt.Errorf("adapter-mode ws-json requires --bridge-config with a ws_json block")
		}
		adapter = chatbridge.NewWSJSONAdapter(*bcfg.WSJSON)
	case "console":
		adapter = chatbridge.NewConsoleAdapter(in, out, "console-group")
	default:
		return fmt.Errorf("unsupported adapter-mode %q (expected stdio, ws-json, or console)", mode)
	}

	bridge, err := chatbridge.NewBridge(mgr, secret, ch, sf, adapter)
	if err != nil {
		return err
	}
	return bridge.Run(ctx)
}
