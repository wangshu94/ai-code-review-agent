package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/logger"
	"github.com/codereview/agent/internal/store"
	"github.com/codereview/agent/internal/telemetry"
)

func main() {
	log := logger.New().With(slog.String("component", "api"))

	cfg, err := config.Load()
	if err != nil {
		log.Error("config load failed", logger.Err(err))
		os.Exit(1)
	}

	ctx := context.Background()

	// Initialise OpenTelemetry.
	shutdown, err := telemetry.Init(ctx, "api")
	if err != nil {
		log.Warn("telemetry init failed (continuing without tracing)", logger.Err(err))
	} else {
		defer func() {
			shutdownCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
			defer c()
			_ = shutdown(shutdownCtx)
		}()
	}

	db, err := store.NewDB(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("db connect failed", logger.Err(err))
		os.Exit(1)
	}
	defer db.Close()

	cache, err := store.NewCache(ctx, cfg.RedisURL)
	if err != nil {
		log.Error("redis connect failed", logger.Err(err))
		os.Exit(1)
	}
	defer cache.Close()

	obj, err := store.NewObjectStore(ctx, cfg.S3Endpoint, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey, cfg.S3Bucket)
	if err != nil {
		log.Error("object store connect failed", logger.Err(err))
		os.Exit(1)
	}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(30 * time.Second))
	// Structured access log via slog.
	r.Use(slogMiddleware(log))

	// Wrap router with OTel HTTP instrumentation (uses global TracerProvider set by telemetry.Init).
	handler := otelhttp.NewHandler(r, "api.request")

	registerRoutes(r, cfg, db, cache, obj)

	// Prometheus metrics endpoint (not traced).
	r.Handle("/metrics", promhttp.Handler())

	addr := fmt.Sprintf(":%s", cfg.APIPort)
	srv := &http.Server{
		Addr:    addr,
		Handler: handler,
	}

	go func() {
		log.Info("API server listening", slog.String("addr", addr))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Error("server error", logger.Err(err))
			os.Exit(1)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Info("shutting down API server...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown error", logger.Err(err))
	}
	log.Info("API server stopped")
}

// slogMiddleware returns a chi middleware that logs each request as a structured JSON line.
func slogMiddleware(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			log.InfoContext(r.Context(), "request",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", ww.Status()),
				slog.Duration("latency", time.Since(start)),
				slog.String("request_id", middleware.GetReqID(r.Context())),
			)
		})
	}
}
