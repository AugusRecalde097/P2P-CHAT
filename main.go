package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"p2p-chat/cli"
	"p2p-chat/node"
	"p2p-chat/tui"
)

type appOptions struct {
	port   string
	nick   string
	mode   string
	useCLI bool
}

func parseArgs(args []string) (string, string) {
	port := "5000"
	nick := "anon"

	switch len(args) {
	case 2:
		if _, err := strconv.Atoi(args[1]); err == nil {
			port = args[1]
		} else {
			nick = args[1]
		}
	case 3:
		if _, err := strconv.Atoi(args[1]); err == nil {
			port = args[1]
			nick = args[2]
		} else if _, err := strconv.Atoi(args[2]); err == nil {
			nick = args[1]
			port = args[2]
		} else {
			port = args[1]
			nick = args[2]
		}
	}

	return port, nick
}

func parseOptions(args []string) (appOptions, error) {
	if len(args) == 0 {
		return appOptions{}, fmt.Errorf("faltan argumentos de ejecución")
	}

	options := appOptions{mode: "prod"}
	positionals := []string{args[0]}
	modeSeen := false

	for i := 1; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--cli":
			options.useCLI = true
		case arg == "--mode":
			if modeSeen {
				return appOptions{}, fmt.Errorf("--mode solo puede especificarse una vez")
			}
			if i+1 >= len(args) {
				return appOptions{}, fmt.Errorf("falta el valor de --mode (dev o prod)")
			}
			i++
			options.mode = args[i]
			modeSeen = true
		case strings.HasPrefix(arg, "--mode="):
			if modeSeen {
				return appOptions{}, fmt.Errorf("--mode solo puede especificarse una vez")
			}
			options.mode = strings.TrimPrefix(arg, "--mode=")
			modeSeen = true
		case strings.HasPrefix(arg, "--"):
			return appOptions{}, fmt.Errorf("flag desconocido: %s", arg)
		default:
			positionals = append(positionals, arg)
		}
	}

	if options.mode != "dev" && options.mode != "prod" {
		return appOptions{}, fmt.Errorf("modo inválido %q: usa dev o prod", options.mode)
	}

	options.port, options.nick = parseArgs(positionals)
	port, err := strconv.Atoi(options.port)
	if err != nil || port < 1 || port > 65535 {
		return appOptions{}, fmt.Errorf("puerto inválido %q: debe estar entre 1 y 65535", options.port)
	}
	options.port = strconv.Itoa(port)
	return options, nil
}

func identityPathFor(mode, port, configuredPath string) string {
	if mode == "dev" {
		return fmt.Sprintf("identity-dev-%s.json", port)
	}
	if configuredPath != "" {
		return configuredPath
	}
	return "identity.json"
}

func main() {
	options, err := parseOptions(os.Args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\nUso: go run . [--mode dev|prod] [--cli] [puerto] [nick]\n", err)
		os.Exit(2)
	}

	identityPath := identityPathFor(options.mode, options.port, os.Getenv("P2P_CHAT_IDENTITY_FILE"))
	n, err := node.LoadOrCreateNode(identityPath, options.nick)
	if err != nil {
		fmt.Fprintf(os.Stderr, "no se pudo cargar la identidad: %v\n", err)
		os.Exit(1)
	}

	n.StartListening(options.port)
	if options.useCLI {
		commandLine := cli.NewCLI(n)
		go commandLine.ListenEvents()
		commandLine.Start()
		return
	}
	if err := tui.Run(n, tui.Options{Mode: options.mode}); err != nil {
		fmt.Fprintf(os.Stderr, "no se pudo iniciar la TUI: %v\n", err)
		os.Exit(1)
	}
}
