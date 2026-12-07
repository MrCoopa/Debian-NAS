package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"debian-nas/internal/api"
	"debian-nas/internal/cloudsync"
	"debian-nas/internal/config"
	"debian-nas/internal/disks"
	"debian-nas/internal/shares"
	"debian-nas/internal/system"
	"debian-nas/internal/web"
	"debian-nas/internal/zfs"
)

func main() {
	port := flag.Int("port", 8080, "Web UI and API port")
	host := flag.String("host", "0.0.0.0", "Bind address")
	configPath := flag.String("config", "/etc/nas/config.json", "Path to config file")
	mock := flag.Bool("mock", false, "Force mock mode (simulated ZFS and Disks)")
	flag.Parse()

	explicitFlags := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		explicitFlags[f.Name] = true
	})

	log.Println("=====================================================")
	log.Println("  Debian NAS Daemon (Debian 13 Trixie + OpenZFS)     ")
	log.Println("=====================================================")

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		log.Printf("[WARN] Could not load config at %s, using defaults: %v", *configPath, err)
		cfg = config.DefaultConfig()
	}

	if explicitFlags["port"] {
		cfg.Port = *port
	}
	if explicitFlags["host"] {
		cfg.Host = *host
	}
	if explicitFlags["mock"] {
		cfg.MockMode = *mock
	}

	// Sub-fs for static files
	staticSub, err := web.GetFS()
	if err != nil {
		log.Fatalf("Embedding static assets failed: %v", err)
	}

	// Initialize core collectors & managers
	sysCollector := system.NewCollector(cfg.MockMode)
	diskMgr := disks.NewManager(cfg.MockMode, cfg.HdIdleConfig)
	zfsMgr := zfs.NewManager(cfg.MockMode)
	shareMgr := shares.NewManager(cfg.MockMode, cfg.SambaConfDir, cfg.NfsConfFile)
	cloudMgr := cloudsync.NewManager(cfg.MockMode, cfg.RcloneConfig)

	// API & Web Server
	srv := api.NewServer(cfg, sysCollector, diskMgr, zfsMgr, shareMgr, cloudMgr, staticSub)

	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	handler := srv.Routes()

	if cfg.TLSEnabled && !cfg.MockMode {
		certPath := cfg.TLSCertPath
		if certPath == "" {
			certPath = system.DefaultTLSCertPath
		}
		keyPath := cfg.TLSKeyPath
		if keyPath == "" {
			keyPath = system.DefaultTLSKeyPath
		}
		httpsPort := cfg.HTTPSPort
		if httpsPort <= 0 {
			httpsPort = 8443
		}
		if _, err := os.Stat(certPath); os.IsNotExist(err) {
			if genErr := system.GenerateSelfSignedCert(certPath, keyPath, nil); genErr != nil {
				log.Printf("[WARN] Failed auto-generating TLS certificate: %v", genErr)
			} else {
				log.Printf("[INFO] Generated self-signed ECDSA TLS certificate at %s", certPath)
			}
		}

		httpsAddr := fmt.Sprintf("%s:%d", cfg.Host, httpsPort)
		httpsServer := &http.Server{
			Addr:         httpsAddr,
			Handler:      handler,
			ReadTimeout:  30 * time.Second,
			WriteTimeout: 180 * time.Second,
			IdleTimeout:  120 * time.Second,
		}
		go func() {
			log.Printf("[INFO] HTTPS Web UI & API active at: https://%s", httpsAddr)
			if err := httpsServer.ListenAndServeTLS(certPath, keyPath); err != nil && err != http.ErrServerClosed {
				log.Printf("[ERROR] HTTPS server error: %v", err)
			}
		}()

		if cfg.RedirectHTTP {
			redirectHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hostOnly := r.Host
				if idx := strings.LastIndex(hostOnly, ":"); idx != -1 && !strings.HasSuffix(hostOnly, "]") {
					hostOnly = hostOnly[:idx]
				}
				target := fmt.Sprintf("https://%s:%d%s", hostOnly, httpsPort, r.URL.RequestURI())
				if httpsPort == 443 {
					target = fmt.Sprintf("https://%s%s", hostOnly, r.URL.RequestURI())
				}
				http.Redirect(w, r, target, http.StatusTemporaryRedirect)
			})
			handler = redirectHandler
		}
	}

	httpServer := &http.Server{
		Addr:         addr,
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 180 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		log.Printf("[INFO] Web UI & API active at: http://%s (or http://localhost:%d)", addr, cfg.Port)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[ERROR] HTTP Server crashed: %v", err)
		}
	}()

	// Graceful shutdown
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	log.Println("\n[INFO] Shutting down Debian NAS daemon...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[WARN] HTTP server shutdown error: %v", err)
	}
	log.Println("[INFO] Debian NAS daemon stopped cleanly.")
}
