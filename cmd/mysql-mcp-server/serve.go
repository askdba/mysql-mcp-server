// cmd/mysql-mcp-server/serve.go
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/askdba/mysql-mcp-server/internal/config"
)

// httpShutdownTimeout bounds graceful shutdown of the HTTP servers.
const httpShutdownTimeout = 30 * time.Second

// serveUntilSignal runs srv until SIGINT or SIGTERM, then shuts it down gracefully.
// It is shared by the REST API and the MCP HTTP transport. A nil ln makes srv listen
// itself; a non-nil ln (from a --daemon parent) is served on directly.
func serveUntilSignal(srv *http.Server, certFile, keyFile string, ln net.Listener) error {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	return serveUntilOnListener(srv, certFile, keyFile, ln, stop)
}

// serveUntil runs srv (TLS when certFile is set) until stop receives a value, then calls
// srv.Shutdown with httpShutdownTimeout. It returns a listen/serve error, or nil after a
// shutdown.
func serveUntil(srv *http.Server, certFile, keyFile string, stop <-chan os.Signal) error {
	return serveUntilOnListener(srv, certFile, keyFile, nil, stop)
}

// serveUntilOnListener is serveUntil with an optional already-bound listener, used
// when a --daemon child inherits the parent's preflight listener instead of binding.
func serveUntilOnListener(srv *http.Server, certFile, keyFile string, ln net.Listener, stop <-chan os.Signal) error {
	errCh := make(chan error, 1)
	go func() {
		switch {
		case ln != nil && certFile != "":
			errCh <- srv.ServeTLS(ln, certFile, keyFile)
		case ln != nil:
			errCh <- srv.Serve(ln)
		case certFile != "":
			errCh <- srv.ListenAndServeTLS(certFile, keyFile)
		default:
			errCh <- srv.ListenAndServe()
		}
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("HTTP server error: %w", err)
	case <-stop:
	}

	logInfo("Shutdown signal received, stopping server...", nil)
	ctx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logError("Server shutdown error", map[string]interface{}{"error": err.Error()})
	} else {
		logInfo("Server stopped gracefully", nil)
	}
	return nil
}

// preflightListener checks what would otherwise fail only after --daemon has forked, in
// a child whose output is discarded: the MCP HTTP TLS key pair and the listen address.
// It returns the open listener so a --daemon parent can pass it to the child, which then
// never has to bind the address a second time.
func preflightListener(c *config.Config) (net.Listener, error) {
	addr := ":" + strconv.Itoa(c.HTTPPort) // REST API (startHTTPServer)
	if !c.HTTPMode && c.Transport == config.TransportHTTP {
		addr = net.JoinHostPort(c.MCPHTTPBind, strconv.Itoa(c.HTTPPort))
		if c.MCPHTTPTLSCert != "" {
			if _, err := tls.LoadX509KeyPair(c.MCPHTTPTLSCert, c.MCPHTTPTLSKey); err != nil {
				return nil, fmt.Errorf("MCP HTTP TLS certificate/key: %w", err)
			}
		}
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("cannot listen on %s: %w", addr, err)
	}
	return l, nil
}

// preflightHTTPListener checks the preflight conditions without keeping the port bound.
func preflightHTTPListener(c *config.Config) error {
	l, err := preflightListener(c)
	if err != nil {
		return err
	}
	return l.Close()
}
