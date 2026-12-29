//go:build !windows

package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/askdba/mysql-mcp-server/internal/config"
)

func TestPreflightListenerKeepsPortBound(t *testing.T) {
	_, port, err := net.SplitHostPort(freeAddr(t))
	if err != nil {
		t.Fatal(err)
	}
	p := 0
	_, _ = fmt.Sscan(port, &p)
	ln, err := preflightListener(&config.Config{Transport: config.TransportHTTP, MCPHTTPBind: "127.0.0.1", HTTPPort: p})
	if err != nil {
		t.Fatalf("preflightListener: %v", err)
	}
	defer ln.Close()

	// While the parent holds the listener, nobody else can take the port.
	if other, err := net.Listen("tcp", ln.Addr().String()); err == nil {
		_ = other.Close()
		t.Fatal("port could be bound by another process while preflight listener is open")
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close preflight listener: %v", err)
	}
	// After the parent lets go (or exits), the port is free again.
	other, err := net.Listen("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("port still busy after close: %v", err)
	}
	_ = other.Close()
}

func TestServeUntilOnInheritedListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	// srv.Addr points somewhere else on purpose: serving must use ln, not bind srv.Addr.
	srv := &http.Server{Addr: "127.0.0.1:1", Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "inherited")
	})}
	stop := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- serveUntilOnListener(srv, "", "", ln, stop) }()

	resp, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("GET on inherited listener: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "inherited" {
		t.Fatalf("body = %q, want %q", body, "inherited")
	}

	stop <- os.Interrupt
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serveUntilOnListener after stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveUntilOnListener did not return after stop")
	}
}

func TestInheritedDaemonListenerNilWithoutEnv(t *testing.T) {
	t.Setenv(daemonListenerEnv, "")
	if ln := inheritedDaemonListener(); ln != nil {
		ln.Close()
		t.Fatal("expected nil listener when env marker is empty")
	}
}

// TestDaemonChildInheritsListenerFd hands a bound listener to a subprocess via
// ExtraFiles and the env marker, then closes the parent's copy and checks that
// the child still serves on the very same port.
func TestDaemonChildInheritsListenerFd(t *testing.T) {
	if os.Getenv("DAEMON_LISTENER_TEST_HELPER") == "1" {
		ln := inheritedDaemonListener()
		if ln == nil {
			os.Exit(2)
		}
		conn, err := ln.Accept()
		if err != nil {
			os.Exit(3)
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
		_ = conn.Close()
		_ = ln.Close()
		os.Exit(0)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	file, err := listenerFile(ln)
	if err != nil {
		ln.Close()
		t.Fatalf("listenerFile: %v", err)
	}
	defer file.Close()

	cmd := exec.Command(os.Args[0], "-test.run=TestDaemonChildInheritsListenerFd") // #nosec G204 -- test re-execs itself
	cmd.ExtraFiles = []*os.File{file}                                              // fd 3
	cmd.Env = append(os.Environ(), daemonListenerEnv+"=3", "DAEMON_LISTENER_TEST_HELPER=1")
	if err := cmd.Start(); err != nil {
		ln.Close()
		t.Fatalf("start child: %v", err)
	}
	// Parent lets go of the port, just like --daemon's parent exiting.
	_ = ln.Close()

	resp, err := http.Get("http://" + addr + "/")
	if err != nil {
		_ = cmd.Wait()
		t.Fatalf("child did not serve on the inherited port: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child exited with error: %v", err)
	}
}
