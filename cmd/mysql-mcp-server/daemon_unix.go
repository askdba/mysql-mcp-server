//go:build !windows

package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// daemonListenerEnv marks that the daemon child already holds the listener its
// parent bound during preflight. The value is the inherited file descriptor.
const daemonListenerEnv = "MYSQL_MCP_DAEMON_LISTENER_FD"

// maybeDaemonize forks the process and exits the parent when --daemon is set.
// The child process is started in a new session (detached from terminal).
// Only makes sense when running in HTTP mode; caller should avoid passing --daemon for stdio MCP.
//
// ln is the listener bound during preflight. It is handed to the child via
// ExtraFiles (fd 3, recorded in daemonListenerEnv) so the child never rebinds
// the port and another process cannot take it in between.
func maybeDaemonize(parsed parsedArgs, ln net.Listener) {
	if !parsed.daemon {
		return
	}
	// Build child args: same as current but without --daemon and -d
	args := make([]string, 0, len(os.Args)-1)
	for _, a := range os.Args[1:] {
		if a == "--daemon" || a == "-d" {
			continue
		}
		args = append(args, a)
	}
	cmd := exec.CommandContext(context.Background(), os.Args[0], args...) // #nosec G204 G702 -- re-execs this binary with its own args for --daemon
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if ln != nil {
		file, err := listenerFile(ln)
		if err != nil {
			fmt.Fprintf(os.Stderr, "daemon: cannot hand listener to child: %v\n", err)
			os.Exit(1)
		}
		defer file.Close()
		cmd.ExtraFiles = []*os.File{file} // first entry is fd 3
		cmd.Env = append(cmd.Env, daemonListenerEnv+"=3")
	}

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "daemon: failed to start child: %v\n", err)
		os.Exit(1)
	}
	// The child holds its own descriptor from here on; close the parent's copy so the
	// port is not kept open by a process that is about to exit.
	if ln != nil {
		_ = ln.Close()
	}
	os.Exit(0)
}

// listenerFile duplicates the underlying descriptor of ln so it can be passed in ExtraFiles.
func listenerFile(ln net.Listener) (*os.File, error) {
	filer, ok := ln.(interface{ File() (*os.File, error) })
	if !ok {
		return nil, fmt.Errorf("listener type %T has no File method", ln)
	}
	return filer.File()
}

// inheritedDaemonListener returns the listener passed by a --daemon parent, or nil
// when the process was not started in daemon mode.
func inheritedDaemonListener() net.Listener {
	v := os.Getenv(daemonListenerEnv)
	if v == "" {
		return nil
	}
	// Only consume once; a grandchild must not think the same fd belongs to it.
	_ = os.Unsetenv(daemonListenerEnv)
	fd, err := strconv.Atoi(v)
	if err != nil || fd < 0 {
		return nil
	}
	f := os.NewFile(uintptr(fd), "daemon-listener")
	if f == nil {
		return nil
	}
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil
	}
	return ln
}
