// Command weft runs the standalone HTTP, SSE, and Streamable HTTP MCP server.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/httpapi"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--healthcheck" || os.Args[1] == "-healthcheck") {
		if err := runHealthcheck(); err != nil {
			fmt.Fprintf(os.Stderr, "[weft] healthcheck failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		log.Fatalf("[weft] %v", err)
	}
}

func runHealthcheck() error {
	port := "3000"
	if p := strings.TrimSpace(os.Getenv("PORT")); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			port = strconv.Itoa(n)
		}
	}
	cli := &http.Client{Timeout: 3 * time.Second}
	resp, err := cli.Get("http://127.0.0.1:" + port + "/api/projects")
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return nil
}

func run() error {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}

	dataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if dataDir == "" {
		dataDir = filepath.Join(cwd, "data")
	}

	host := strings.TrimSpace(os.Getenv("HOST"))
	if host == "" {
		host = "127.0.0.1"
	}

	port, err := parsePort(os.Getenv("PORT"))
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("listen %s: %w", net.JoinHostPort(host, strconv.Itoa(port)), err)
	}
	actualPort := port
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		actualPort = addr.Port
	}

	publicURL := strings.TrimSpace(os.Getenv("PUBLIC_URL"))
	if publicURL == "" {
		publicURL = fmt.Sprintf("http://localhost:%d", actualPort)
	}
	publicURL = strings.TrimRight(publicURL, "/")

	var allowedHosts []string
	if rawAllowed := os.Getenv("ALLOWED_HOSTS"); rawAllowed != "" {
		for _, part := range strings.Split(rawAllowed, ",") {
			if clean := strings.TrimSpace(part); clean != "" {
				allowedHosts = append(allowedHosts, clean)
			}
		}
	}

	persistMs := 0 // 0 -> App default (300ms); <0 -> immediate disk writes
	if rawPersist, ok := os.LookupEnv("PERSIST_THROTTLE_MS"); ok {
		if v, err := strconv.Atoi(strings.TrimSpace(rawPersist)); err == nil {
			if v <= 0 {
				persistMs = -1
			} else {
				persistMs = v
			}
		}
	}

	tabMeasureMs := 0 // 0 -> App default (500ms); <0 -> disabled
	if rawTab, ok := os.LookupEnv("TAB_MEASURE_MS"); ok {
		if v, err := strconv.Atoi(strings.TrimSpace(rawTab)); err == nil {
			if v <= 0 {
				tabMeasureMs = -1
			} else {
				tabMeasureMs = v
			}
		}
	}

	var renderIdle time.Duration
	if rawIdle := strings.TrimSpace(os.Getenv("RENDER_IDLE_MS")); rawIdle != "" {
		if ms, err := strconv.Atoi(rawIdle); err == nil && ms > 0 {
			renderIdle = time.Duration(ms) * time.Millisecond
		}
	}

	version := readPackageVersion(filepath.Join(cwd, "package.json"))
	publicDir := filepath.Join(cwd, "public")
	staticFS := os.DirFS(publicDir)

	a, err := app.New(app.Config{
		DataDir:           dataDir,
		PublicURL:         publicURL,
		Host:              host,
		Port:              actualPort,
		Version:           version,
		AllowedHosts:      allowedHosts,
		PersistThrottleMs: persistMs,
		TabMeasureMs:      tabMeasureMs,
		ChromePath:        os.Getenv("CHROME_PATH"),
		RenderIdle:        renderIdle,
		StaticFS:          staticFS,
	})
	if err != nil {
		_ = ln.Close()
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := a.Start(ctx); err != nil {
		_ = ln.Close()
		return err
	}

	handler := httpapi.NewHandler(a)
	srv := &http.Server{Handler: handler}
	httpapi.ConfigureServer(srv) // read/idle timeouts and a header size limit

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("weft UI   %s\n", publicURL)
		fmt.Printf("weft MCP  %s/mcp\n", publicURL)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case serveErr := <-errCh:
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Shutdown(shutCtx)
		return serveErr
	case <-ctx.Done():
		// Stop headless Chrome and close SSE streams first so in-flight renders/streams and
		// browser sockets close immediately, letting srv.Shutdown return before external SIGKILL timers.
		a.SSE.CloseAll()
		a.Renderer.Stop()
		httpShutCtx, httpCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer httpCancel()
		if err := srv.Shutdown(httpShutCtx); err != nil {
			_ = srv.Close()
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.Shutdown(shutCtx); err != nil {
			log.Printf("[weft] flush on signal failed: %v", err)
		}
		return <-errCh
	}
}

func readPackageVersion(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "0.3.0"
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &pkg) == nil && pkg.Version != "" {
		return pkg.Version
	}
	return "0.3.0"
}

// parsePort reads $PORT: empty means 3000, 0 means any free port. A typo used to fall back to 3000 silently,
// so the server came up somewhere other than where the user (and their MCP config) expected.
func parsePort(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 3000, nil
	}
	p, err := strconv.Atoi(raw)
	if err != nil || p < 0 || p > 65535 {
		return 0, fmt.Errorf("invalid PORT %q: use a number from 0 to 65535 (0 picks a free port)", raw)
	}
	return p, nil
}
