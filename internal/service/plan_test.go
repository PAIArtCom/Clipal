package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecutePlanDryRun(t *testing.T) {
	t.Parallel()

	plan := &Plan{
		Notes:   []string{"note"},
		Mkdirs:  []string{"/tmp/clipal"},
		Removes: []string{"/tmp/clipal.old"},
		Commands: []Command{
			{Path: "echo", Args: []string{"hello world"}},
		},
	}

	out, err := ExecutePlan(context.Background(), plan, true)
	if err != nil {
		t.Fatalf("ExecutePlan: %v", err)
	}

	for _, want := range []string{
		"note",
		"mkdir -p /tmp/clipal",
		"rm /tmp/clipal.old",
		"echo 'hello world'",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, out)
		}
	}
}

func TestShellEscape(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "Simple", input: "clipal", want: "clipal"},
		{name: "Empty", input: "", want: "''"},
		{name: "NeedsQuotes", input: "hello world", want: "'hello world'"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := shellEscape(tt.input); got != tt.want {
				t.Fatalf("shellEscape(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestRunCommandWithRetries(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "attempt")
	script := `if [ -f "$1" ]; then echo ok; exit 0; fi; touch "$1"; echo transient >&2; exit 1`
	out, err := runCommandWithRetries(context.Background(), Command{
		Path:       "sh",
		Args:       []string{"-c", script, "sh", marker},
		Retries:    2,
		RetryDelay: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected retry success, got err=%v out=%q", err, string(out))
	}
	if strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("output = %q, want ok", string(out))
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("marker file missing: %v", statErr)
	}
}
