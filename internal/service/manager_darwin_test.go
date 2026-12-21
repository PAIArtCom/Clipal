//go:build darwin

package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildLaunchdPlist_EscapesAndOptionalPaths(t *testing.T) {
	got := buildLaunchdPlist(`/Applications/Clipal & Tools/clipal`, `/tmp/clipal "config"`, `/tmp/stdout's.log`, `/tmp/stderr<&>.log`)

	for _, want := range []string{
		`<string>/Applications/Clipal &amp; Tools/clipal</string>`,
		`<string>/tmp/clipal &quot;config&quot;</string>`,
		`<key>StandardOutPath</key>`,
		`<string>/tmp/stdout&apos;s.log</string>`,
		`<key>StandardErrorPath</key>`,
		`<string>/tmp/stderr&lt;&amp;&gt;.log</string>`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected plist to contain %q\n%s", want, got)
		}
	}
}

func TestDarwinManagerPlan_InstallAndStatus(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	manager := darwinManager{}
	opts := Options{
		BinaryPath: "/usr/local/bin/clipal",
		ConfigDir:  "/tmp/clipal",
		StdoutPath: "/tmp/clipal.stdout.log",
		StderrPath: "/tmp/clipal.stderr.log",
	}

	installPlan, err := manager.Plan(ActionInstall, opts)
	if err != nil {
		t.Fatalf("Plan install: %v", err)
	}
	if len(installPlan.Mkdirs) != 1 || !strings.Contains(installPlan.Mkdirs[0], filepath.Join("Library", "LaunchAgents")) {
		t.Fatalf("mkdirs = %#v", installPlan.Mkdirs)
	}
	if len(installPlan.Writes) != 1 {
		t.Fatalf("writes = %#v", installPlan.Writes)
	}
	if installPlan.Writes[0].Perm != 0o644 {
		t.Fatalf("perm = %v, want 0644", installPlan.Writes[0].Perm)
	}
	if !strings.Contains(string(installPlan.Writes[0].Content), "StandardOutPath") {
		t.Fatalf("expected plist content in write")
	}
	if len(installPlan.Commands) != 2 {
		t.Fatalf("commands = %#v", installPlan.Commands)
	}
	if installPlan.Commands[0].Path != "launchctl" || installPlan.Commands[0].Args[0] != "bootstrap" {
		t.Fatalf("first command = %#v", installPlan.Commands[0])
	}
	if installPlan.Commands[1].Args[0] != "kickstart" {
		t.Fatalf("second command = %#v", installPlan.Commands[1])
	}

	plistPath := filepath.Join(home, "Library", "LaunchAgents", darwinLaunchdLabel+".plist")
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(plistPath, []byte("plist"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	statusPlan, err := manager.Plan(ActionStatus, opts)
	if err != nil {
		t.Fatalf("Plan status: %v", err)
	}
	if len(statusPlan.Commands) != 1 || statusPlan.Commands[0].Args[0] != "print" {
		t.Fatalf("status commands = %#v", statusPlan.Commands)
	}

	restartPlan, err := manager.Plan(ActionRestart, opts)
	if err != nil {
		t.Fatalf("Plan restart: %v", err)
	}
	if len(restartPlan.Commands) != 3 {
		t.Fatalf("restart commands = %#v, want bootout + bootstrap + kickstart", restartPlan.Commands)
	}
	if restartPlan.Commands[0].Args[0] != "bootout" || !restartPlan.Commands[0].IgnoreError {
		t.Fatalf("restart first command = %#v, want best-effort bootout", restartPlan.Commands[0])
	}
	if restartPlan.Commands[1].Args[0] != "bootstrap" || restartPlan.Commands[1].Retries == 0 {
		t.Fatalf("restart second command = %#v, want retried bootstrap", restartPlan.Commands[1])
	}
	if restartPlan.Commands[2].Args[0] != "kickstart" {
		t.Fatalf("restart third command = %#v, want kickstart", restartPlan.Commands[2])
	}
	for _, arg := range restartPlan.Commands[2].Args {
		if arg == "-k" {
			t.Fatalf("restart kickstart should not pass -k after bootstrap: %#v", restartPlan.Commands[2].Args)
		}
	}

	forceOpts := opts
	forceOpts.Force = true
	forceInstallPlan, err := manager.Plan(ActionInstall, forceOpts)
	if err != nil {
		t.Fatalf("Plan install --force: %v", err)
	}
	if len(forceInstallPlan.Commands) != 3 ||
		forceInstallPlan.Commands[0].Args[0] != "bootout" ||
		forceInstallPlan.Commands[1].Args[0] != "bootstrap" ||
		forceInstallPlan.Commands[1].Retries == 0 ||
		forceInstallPlan.Commands[2].Args[0] != "kickstart" {
		t.Fatalf("force install commands = %#v", forceInstallPlan.Commands)
	}
}
