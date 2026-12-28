package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Denberg28/Agry/internal/api"
	"github.com/Denberg28/Agry/internal/config"
	"github.com/Denberg28/Agry/internal/events"
	"github.com/Denberg28/Agry/internal/network"
	"github.com/Denberg28/Agry/internal/store"
	"github.com/Denberg28/Agry/internal/syncbridge"
	"github.com/Denberg28/Agry/web"
)

// Entrypoint — Build metadata injected via -ldflags during release packaging.
var (
	buildVersion = config.AppVersion
	buildCommit  = "dev"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "agry error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.Load(args)
	if err != nil {
		return err
	}
	if cfg.ShowVersion {
		fmt.Printf("%s %s (commit %s)\n", config.AppName, buildVersion, buildCommit)
		return nil
	}
	if cfg.RestoreFrom != "" {
		rep, err := store.RestoreFromBackup(context.Background(), cfg.RestoreFrom, cfg.DBPath)
		if err != nil {
			return fmt.Errorf("verified restore failed: %w", err)
		}
		fmt.Printf("Agry verified restore COMPLETE:\n  Source: %s (sha256=%s, schema v%d)\n  Target: %s\n", rep.BackupPath, rep.BackupSHA256, rep.SchemaVersion, rep.TargetDBPath)
		if rep.PreRestoreBackup != "" {
			fmt.Printf("  Safety copy of previous DB: %s\n", rep.PreRestoreBackup)
		}
		return nil
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("initialize local database: %w", err)
	}
	defer func() {
		if closeErr := st.Close(); closeErr != nil {
			logger.Error("database close error", "err", closeErr)
		}
	}()

	// Optional env/CLI cloud bridge seed (preserves existing saved config if flags are omitted).
	if cfg.CloudURL != "" {
		if _, err := st.SaveCloudBridgeConfig(context.Background(), store.CloudBridgeConfig{
			Enabled:     true,
			CloudURL:    cfg.CloudURL,
			CloudPIN:    cfg.CloudPIN,
			IntervalSec: cfg.CloudSyncSec,
		}, cfg.CloudPIN == ""); err != nil {
			logger.Warn("ignored invalid cloud preorder bridge flag", "err", err)
		}
	}

	var uiFS fs.FS
	if cfg.DevUIDir != "" {
		uiFS = os.DirFS(cfg.DevUIDir)
		logger.Info("serving web UI from local dev directory", "dir", cfg.DevUIDir)
	} else {
		uiFS, err = web.StaticFS()
		if err != nil {
			return fmt.Errorf("load embedded web UI: %w", err)
		}
	}

	broker := events.NewBroker()
	bridge := syncbridge.New(st, broker, logger)
	handler := api.NewServer(cfg, st, broker, uiFS)
	handler.SetCloudBridge(bridge)

	bridgeCtx, cancelBridge := context.WithCancel(context.Background())
	defer cancelBridge()
	bridge.Start(bridgeCtx)
	defer bridge.Stop()

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("bind %s: %w (is another Agry instance already running?)", cfg.ListenAddr, err)
	}

	// Server — HTTP timeouts
	// WriteTimeout is intentionally 0 so long-lived SSE station streams remain open.
	httpSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	localURL := cfg.LocalURL(ln.Addr().String())
	logger.Info("Agry POS started",
		"version", buildVersion,
		"url", localURL,
		"listen", ln.Addr().String(),
		"lan_mode", cfg.IsLANExposed(),
		"db", cfg.DBPath,
	)
	var lanBeacon *network.DiscoveryBeacon
	if cfg.IsLANExposed() {
		p := portSuffix(ln.Addr().String())
		httpPort := 8787
		if _, portStr, err := net.SplitHostPort(ln.Addr().String()); err == nil {
			if parsed, err := strconv.Atoi(portStr); err == nil && parsed > 0 {
				httpPort = parsed
			}
		}
		if b, err := network.StartDiscoveryBeacon(bridgeCtx, httpPort, buildVersion, logger); err == nil {
			lanBeacon = b
		} else {
			logger.Warn("LAN UDP discovery beacon unavailable; tablets will use HTTP subnet scan", "err", err)
		}
		logger.Info("LAN multi-station URLs",
			"pos", "http://<this-pc-ip>"+p+"/",
			"kiosk_tablet", "http://<this-pc-ip>"+p+"/kiosk",
			"packing_tablet", "http://<this-pc-ip>"+p+"/packing",
			"pickup_tablet", "http://<this-pc-ip>"+p+"/pickup",
			"customer_display", "http://<this-pc-ip>"+p+"/customer",
			"lan_pin_enabled", cfg.LANPin != "",
		)
	}

	if cfg.OpenBrowser {
		go func() {
			time.Sleep(350 * time.Millisecond)
			if err := openPOSWindow(localURL); err != nil {
				logger.Warn("could not auto-open browser window; open URL manually", "url", localURL, "err", err)
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-errCh:
		if lanBeacon != nil {
			lanBeacon.Stop()
		}
		return err
	case <-sigCtx.Done():
		logger.Info("shutting down Agry POS cleanly...")
		cancelBridge()
		if lanBeacon != nil {
			lanBeacon.Stop()
		}
		bridge.Stop()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	}
}

func portSuffix(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return ""
	}
	return ":" + port
}
