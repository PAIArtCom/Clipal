package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/PAIArtCom/Clipal/internal/service"
)

const exampleWindowsConfigDir = `C:\Users\example\.clipal`

func TestSplitServiceArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		wantAct  string
		wantFlag []string
		wantErr  bool
	}{
		{
			name:     "FlagsAfterAction",
			args:     []string{"install", "--dry-run"},
			wantAct:  "install",
			wantFlag: []string{"--dry-run"},
		},
		{
			name:     "FlagsBeforeAction",
			args:     []string{"--dry-run", "install"},
			wantAct:  "install",
			wantFlag: []string{"--dry-run"},
		},
		{
			name:     "ValueFlagAfterAction",
			args:     []string{"install", "--config-dir", exampleWindowsConfigDir},
			wantAct:  "install",
			wantFlag: []string{"--config-dir", exampleWindowsConfigDir},
		},
		{
			name:     "ValueFlagBeforeAction",
			args:     []string{"--config-dir", exampleWindowsConfigDir, "install"},
			wantAct:  "install",
			wantFlag: []string{"--config-dir", exampleWindowsConfigDir},
		},
		{
			name:     "InlineValueFlag",
			args:     []string{"install", "--config-dir=" + exampleWindowsConfigDir},
			wantAct:  "install",
			wantFlag: []string{"--config-dir=" + exampleWindowsConfigDir},
		},
		{
			name:     "Terminator",
			args:     []string{"--dry-run", "--", "install"},
			wantAct:  "install",
			wantFlag: []string{"--dry-run"},
		},
		{
			name:    "MissingAction",
			args:    []string{"--dry-run"},
			wantErr: true,
		},
		{
			name:    "ExtraArg",
			args:    []string{"install", "extra"},
			wantErr: true,
		},
		{
			name:     "ValueCanStartWithDash",
			args:     []string{"install", "--config-dir", "-weird"},
			wantAct:  "install",
			wantFlag: []string{"--config-dir", "-weird"},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			act, flags, err := splitServiceArgs(tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if act != tt.wantAct {
				t.Fatalf("action=%q want=%q", act, tt.wantAct)
			}
			if !reflect.DeepEqual(flags, tt.wantFlag) {
				t.Fatalf("flags=%#v want=%#v", flags, tt.wantFlag)
			}
		})
	}
}

func TestWaitForServiceReadyWithDeps_WaitsForNewPIDAndTransientErrors(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	statusCalls := 0
	healthCalls := 0
	err := waitForServiceReadyWithDeps(ctx, service.Options{}, []string{"http://127.0.0.1:3333/health"}, 100, serviceReadyDeps{
		pollInterval: 5 * time.Millisecond,
		getStatus: func(context.Context, service.Options) (service.Status, string, error) {
			statusCalls++
			switch statusCalls {
			case 1:
				// Old process still draining; must not short-circuit as healthy.
				return service.Status{Running: true, PID: 100}, "", nil
			case 2:
				// Transient launchd unload window between bootout and bootstrap.
				return service.Status{}, "", errors.New("Could not find service")
			case 3:
				return service.Status{Running: true, PID: 200}, "", nil
			default:
				return service.Status{Running: true, PID: 200}, "", nil
			}
		},
		checkHealth: func(context.Context, []string) healthStatus {
			healthCalls++
			if healthCalls == 1 {
				return healthStatus{OK: false, URL: "http://127.0.0.1:3333/health", Error: "connection refused"}
			}
			return healthStatus{OK: true, URL: "http://127.0.0.1:3333/health", HTTPStatus: 200}
		},
	})
	if err != nil {
		t.Fatalf("waitForServiceReadyWithDeps: %v", err)
	}
	if statusCalls < 4 {
		t.Fatalf("statusCalls = %d, want at least 4", statusCalls)
	}
	if healthCalls != 2 {
		t.Fatalf("healthCalls = %d, want 2 (must not probe old PID 100)", healthCalls)
	}
}

func TestWaitForServiceReadyWithDeps_ReportsDetailedTimeoutError(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	err := waitForServiceReadyWithDeps(ctx, service.Options{}, []string{"http://127.0.0.1:3333/health"}, 100, serviceReadyDeps{
		pollInterval: 5 * time.Millisecond,
		getStatus: func(context.Context, service.Options) (service.Status, string, error) {
			return service.Status{
				Running:    true,
				PID:        200,
				LastExit:   "OS_REASON_CODESIGNING",
				Detail:     "state=running",
				StderrPath: "/tmp/launchd-stderr.log",
			}, "", nil
		},
		checkHealth: func(context.Context, []string) healthStatus {
			return healthStatus{OK: false, URL: "http://127.0.0.1:3333/health", Error: "connection refused"}
		},
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	msg := err.Error()
	for _, want := range []string{
		"running=true",
		"pid=200",
		"last_exit=OS_REASON_CODESIGNING",
		"detail=state=running",
		"health=http://127.0.0.1:3333/health: connection refused",
		"stderr=/tmp/launchd-stderr.log",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("timeout error missing %q: %s", want, msg)
		}
	}
}
