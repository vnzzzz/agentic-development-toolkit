package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const defaultSupervisorRoot = "/var/lib/agentic-dev/dispatcher-state/supervisor"

func configuredAutostartRoot() string {
	if os.Getenv("AGENT_DISPATCHER_AUTOSTART") != "1" {
		return ""
	}
	if root := os.Getenv("AGENT_DISPATCHER_STATE_ROOT"); root != "" {
		return root
	}
	return defaultSupervisorRoot
}

// Lifecycle hooks are advisory: a delegation problem must not prevent
// the Owner from attaching to the container and developing directly.
func autoStartIfEnabled(authorizedRoot string) {
	root := configuredAutostartRoot()
	if root == "" || (authorizedRoot != "" && root != authorizedRoot) {
		return
	}
	if err := autostartSupervisor(root); err != nil {
		fmt.Fprintln(os.Stderr, "DISPATCHER_AUTOSTART_BLOCKED:", err)
	}
}

func autostartSupervisor(root string) error {
	if os.Geteuid() == 0 {
		return errors.New("autostart requires the non-root development user")
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == filepath.Dir(root) {
		return errors.New("absolute supervisor state root required")
	}
	parent := filepath.Dir(root)
	if err := canonicalDir(parent); err != nil {
		return errors.New("provision the dedicated state mount with owner mode 0700 first")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "/usr/bin/findmnt", "--mountpoint", parent, "--noheadings").Run(); err != nil {
		return errors.New("dedicated persistent state mount required")
	}
	// Serialize simultaneous postStart/postAttach/authorize requests, not
	// supervisor polling. Never hold inventory.lock during authentication.
	lock, err := lockProject(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		fmt.Println("DISPATCHER_AUTOSTART_NO_GRANT; authorize first")
		return nil
	} else if err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, realGit, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return errors.New("run from the configured development checkout")
	}
	return ensureSupervisorState(root, strings.TrimSpace(string(out)), startSupervisor, lockDispatcher)
}

func ensureSupervisorState(root, workspace string, start func(string, bool) error, lockContainer func() (*os.File, error)) error {
	i, grants, err := snapshotInventory(root)
	if err != nil {
		return err
	}
	if i.Workspace != workspace {
		return errors.New("checkout differs from retained supervisor workspace")
	}
	if supervisorStopped(root) {
		fmt.Println("DISPATCHER_AUTOSTART_STOPPED; owner STOP retained")
		return nil
	}
	lock, err := lockState(root)
	if errors.Is(err, errDispatcherLocked) {
		lifecycle, readErr := readLifecycle(root, i.Identity)
		if readErr == nil && lifecycle != nil && (lifecycle.Phase == "ACTIVE" || lifecycle.Phase == "STARTING") {
			fmt.Println("DISPATCHER_AUTOSTART_ALREADY_LOCKED; no second start")
			return nil
		}
	}
	if err != nil {
		return err
	}
	readyErr := supervisorReady(root, i, grants)
	// Release before the existing authenticated detached startup takes
	// its own lock and performs the handshake. Its gates are authoritative.
	if err := lock.Close(); err != nil {
		return err
	}
	if readyErr != nil {
		// Recheck all retained history and the stale ACTIVE phase under both
		// existing locks. Do not replay work or clear STOP. STARTING and
		// HALTED still require the explicit owner recovery procedure.
		if err := recoverSupervisorMode(root, true, lockContainer); err != nil {
			return err
		}
		fmt.Println("DISPATCHER_AUTOSTART_RECOVERED; resolved stale ACTIVE")
	}
	return start(root, true)
}
