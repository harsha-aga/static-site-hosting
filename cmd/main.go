package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"static-site-hosting/middleware"
	"static-site-hosting/routes"
	"static-site-hosting/services"
)

// config holds the server's settings; tests build their own with temp folders and a random port.
type config struct {
	Addr    string // address to listen on, e.g. ":8080"
	DBPath  string // SQLite database file
	DataDir string // folder holding each deployment's files
	APIKey  string // required on management requests; see routes/auth.go
	// KeepDeployments is how many recent deployments each site keeps (plus the live one); 0 keeps all.
	KeepDeployments int

	// ReadHeaderTimeout drops clients that send headers too slowly (the "Slowloris" attack).
	ReadHeaderTimeout time.Duration
	// ReadTimeout and WriteTimeout are generous because a 50 MB upload can be slow.
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	// IdleTimeout closes keep-alive connections that sit unused.
	IdleTimeout time.Duration
	// ShutdownTimeout is how long in-flight requests get to finish on shutdown.
	ShutdownTimeout time.Duration
}

func defaultConfig() config {
	return config{
		Addr:              ":8080",
		KeepDeployments:   routes.DefaultKeepDeployments,
		DBPath:            "./db/database.db",
		DataDir:           "./data",
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		ShutdownTimeout:   30 * time.Second,
	}
}

func main() {
	cfg := defaultConfig()
	flag.StringVar(&cfg.Addr, "addr", cfg.Addr, "address to listen on")
	flag.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database file")
	flag.StringVar(&cfg.DataDir, "data", cfg.DataDir, "folder for deployment files")
	// Prefer the API_KEY env var: flag values are visible to other users in the process list.
	flag.StringVar(&cfg.APIKey, "api-key", os.Getenv("API_KEY"), "API key for the management endpoints (default: $API_KEY)")
	flag.IntVar(&cfg.KeepDeployments, "keep", cfg.KeepDeployments, "recent deployments to keep per site, plus the live one (0 = keep all)")
	flag.Parse()

	// Secure by default: never run the management API without a key.
	if cfg.APIKey == "" {
		cfg.APIKey = generateAPIKey()
		log.Printf("No API key set (API_KEY or -api-key). Generated one for this run:\n\n    %s\n", cfg.APIKey)
	}

	// Ctrl+C or SIGTERM cancels ctx, which starts a graceful shutdown.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg, nil); err != nil {
		log.Fatal(err)
	}
}

// run starts the server, calls ready with its address, and shuts down gracefully when ctx is cancelled.
func run(ctx context.Context, cfg config, ready func(addr string)) error {
	if cfg.APIKey == "" {
		return errors.New("an API key is required")
	}

	// Keep the database across restarts (the starter deleted it); OpenDB applies the SQLite settings.
	db, err := services.OpenDB(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer db.Close()

	// Create the sites and deployments tables if they don't exist yet.
	store, err := services.NewStore(db)
	if err != nil {
		return fmt.Errorf("setting up database: %w", err)
	}
	storage := services.NewStorage(cfg.DataDir)

	// Clean up after a previous crash before accepting any requests.
	if err := recoverInterruptedUploads(store, storage); err != nil {
		return fmt.Errorf("recovering interrupted uploads: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/hello-world", routes.HelloWorldHandler)
	api := routes.NewAPI(store, storage, cfg.APIKey)
	api.KeepDeployments = cfg.KeepDeployments
	api.Register(mux)

	srv := &http.Server{
		Handler:           middleware.LoggingMiddleware(mux),
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", cfg.Addr, err)
	}
	log.Printf("Server starting on %s", ln.Addr())
	if ready != nil {
		ready(ln.Addr().String())
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case err := <-serveErr:
		return err // the server failed on its own
	case <-ctx.Done():
	}

	// Graceful shutdown: refuse new connections and let in-flight requests finish, up to ShutdownTimeout.
	log.Println("Shutting down: finishing in-flight requests...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Println("Server stopped")
	return nil
}

// recoverInterruptedUploads marks stuck "uploading" deployments failed and deletes half-written temp folders.
func recoverInterruptedUploads(store *services.Store, storage *services.Storage) error {
	failed, err := store.FailInterruptedUploads()
	if err != nil {
		return err
	}
	removed, err := storage.RemoveTempDirs()
	if err != nil {
		return err
	}
	if failed > 0 || removed > 0 {
		log.Printf("Recovered from interrupted uploads: %d marked failed, %d temp folders removed", failed, removed)
	}
	return nil
}

// generateAPIKey returns 32 random bytes as hex: far too many to guess.
func generateAPIKey() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Fatalf("generating API key: %v", err)
	}
	return hex.EncodeToString(b)
}
