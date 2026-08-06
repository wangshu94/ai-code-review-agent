package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/codereview/agent/internal/config"
	"github.com/codereview/agent/internal/llmgateway"
	"github.com/codereview/agent/internal/logger"
	"github.com/codereview/agent/internal/orchestrator"
	"github.com/codereview/agent/internal/store"
	"github.com/codereview/agent/internal/telemetry"
)

func main() {
	log := logger.New().With(slog.String("component", "worker"))

	cfg, err := config.Load()
	if err != nil {
		log.Error("config load failed", logger.Err(err))
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Initialise OpenTelemetry (graceful no-op if OTLP endpoint unavailable).
	shutdown, err := telemetry.Init(ctx, "worker")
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

	// Load model registry (new multi-provider path).
	// Falls back to legacy single-provider config if models.yaml is unavailable.
	var modelRegistry *config.ModelRegistry
	var gw *llmgateway.Gateway
	if cfg.ModelsConfigPath != "" {
		if reg, regErr := config.LoadModelRegistry(cfg.ModelsConfigPath); regErr == nil {
			modelRegistry = reg
			gw = llmgateway.NewRegistryGateway(reg)
			log.Info("loaded model registry",
				slog.Int("providers", len(reg.Providers)),
				slog.Int("models", len(reg.ModelChain)))
		} else {
			log.Warn("models.yaml load failed, falling back to legacy config", logger.Err(regErr))
		}
	}
	if gw == nil {
		gw = llmgateway.NewGateway(llmgateway.DefaultConfig(
			cfg.LLMAPIKey, cfg.LLMAPIBaseURL, cfg.LLMPrimaryModel, cfg.LLMLightweightModel,
		))
		log.Info("using legacy single-provider LLM config")
	}

	toolReg, err := config.LoadToolRegistry(cfg.ToolsConfigPath)
	if err != nil {
		log.Error("tools config load failed", logger.Err(err))
		os.Exit(1)
	}
	ruleReg, err := config.LoadRuleRegistry(cfg.RulesConfigPath)
	if err != nil {
		log.Error("rules config load failed", logger.Err(err))
		os.Exit(1)
	}

	worker := orchestrator.NewWorker(orchestrator.WorkerConfig{
		DB:            db,
		Cache:         cache,
		ObjectStore:   obj,
		Gateway:       gw,
		ModelRegistry: modelRegistry,
		ToolReg:       toolReg,
		RuleReg:       ruleReg,
		AppConfig:     cfg,
	})

	// Recover any in-flight tasks from before restart.
	if err := worker.RecoverProcessingTasks(ctx); err != nil {
		log.Warn("task recovery had warnings", logger.Err(err))
	}

	// Start processing loop.
	go func() {
		log.Info("worker started, waiting for tasks")
		for {
			select {
			case <-ctx.Done():
				return
			default:
				if err := worker.ProcessNext(ctx,5*time.Second); err != nil {
					log.Error("worker error", logger.Err(err))
					time.Sleep(time.Second)
				}
			}
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Info("shutting down worker (finishing current shard)...")
	cancel()
	time.Sleep(2 * time.Second) // allow current shard to complete
	log.Info("worker stopped")
}
