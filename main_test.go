package main

import (
	"path/filepath"
	"testing"

	"p2p-chat/node"
)

func TestParseOptionsSupportsModesAndFlagsAroundPositionals(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want appOptions
	}{
		{
			name: "dev mode before positionals",
			args: []string{"p2p-chat", "--mode", "dev", "5001", "Bob"},
			want: appOptions{port: "5001", nick: "Bob", mode: "dev"},
		},
		{
			name: "mode and cli after positionals",
			args: []string{"p2p-chat", "5002", "Carol", "--mode=dev", "--cli"},
			want: appOptions{port: "5002", nick: "Carol", mode: "dev", useCLI: true},
		},
		{
			name: "production remains the default",
			args: []string{"p2p-chat", "5000", "Alice"},
			want: appOptions{port: "5000", nick: "Alice", mode: "prod"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseOptions(test.args)
			if err != nil {
				t.Fatalf("parse options: %v", err)
			}
			if got != test.want {
				t.Fatalf("parse options = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestParseOptionsRejectsInvalidModesAndPorts(t *testing.T) {
	tests := [][]string{
		{"p2p-chat", "--mode"},
		{"p2p-chat", "--mode", "staging"},
		{"p2p-chat", "70000"},
		{"p2p-chat", "--unknown"},
	}

	for _, args := range tests {
		if _, err := parseOptions(args); err == nil {
			t.Errorf("expected parseOptions(%v) to fail", args)
		}
	}
}

func TestIdentityPathForSeparatesDevAndProduction(t *testing.T) {
	if got := identityPathFor("dev", "5001", "custom.json"); got != "identity-dev-5001.json" {
		t.Fatalf("dev identity path = %q, want per-port identity", got)
	}
	if got := identityPathFor("prod", "5001", "custom.json"); got != "custom.json" {
		t.Fatalf("production identity path = %q, want configured path", got)
	}
	if got := identityPathFor("prod", "5001", ""); got != "identity.json" {
		t.Fatalf("default production identity path = %q, want identity.json", got)
	}
}

func TestDevModeCreatesPersistentIdentityPerPort(t *testing.T) {
	firstPath := filepath.Join(t.TempDir(), identityPathFor("dev", "5001", ""))
	secondPath := filepath.Join(t.TempDir(), identityPathFor("dev", "5002", ""))

	first, err := node.LoadOrCreateNode(firstPath, "Alice")
	if err != nil {
		t.Fatalf("create first dev identity: %v", err)
	}
	second, err := node.LoadOrCreateNode(secondPath, "Bob")
	if err != nil {
		t.Fatalf("create second dev identity: %v", err)
	}
	if first.ID == second.ID {
		t.Fatal("expected separate ports to receive separate node identities")
	}

	reloaded, err := node.LoadOrCreateNode(firstPath, "Alice")
	if err != nil {
		t.Fatalf("reload first dev identity: %v", err)
	}
	if reloaded.ID != first.ID {
		t.Fatal("expected a dev identity to persist across restarts")
	}
}
