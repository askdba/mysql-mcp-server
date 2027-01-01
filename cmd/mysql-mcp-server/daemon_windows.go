//go:build windows

package main

import "net"

// maybeDaemonize is a no-op on Windows (no fork/setsid). Use a service manager or
// start the process in the background instead.
func maybeDaemonize(parsed parsedArgs, ln net.Listener) {}

// inheritedDaemonListener is always nil on Windows, where --daemon does not fork
// and the server binds its own address.
func inheritedDaemonListener() net.Listener { return nil }
