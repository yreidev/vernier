package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	vernier "github.com/yreidev/vernier"
	"github.com/yreidev/vernier/internal/admin"
	"github.com/yreidev/vernier/internal/cluster"
	"github.com/yreidev/vernier/internal/config"
	"github.com/yreidev/vernier/internal/domain"
	"github.com/yreidev/vernier/internal/executor"
	"github.com/yreidev/vernier/internal/health"
	"github.com/yreidev/vernier/internal/inflight"
	"github.com/yreidev/vernier/internal/ingress"
	"github.com/yreidev/vernier/internal/notify"
	"github.com/yreidev/vernier/internal/protocol"
	"github.com/yreidev/vernier/internal/ratelimit"
	"github.com/yreidev/vernier/internal/release"
	"github.com/yreidev/vernier/internal/routing"
	"github.com/yreidev/vernier/internal/scheduler"
	"github.com/yreidev/vernier/internal/selfupdate"
	"github.com/yreidev/vernier/internal/session"
	"github.com/yreidev/vernier/internal/store"
	"github.com/yreidev/vernier/internal/telemetry"
	"github.com/yreidev/vernier/internal/upstreamsync"
	"github.com/yreidev/vernier/internal/webembed"

	"github.com/KimMachineGun/automemlimit/memlimit"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

const (
	checkpointKeyHealth    = "health_state"
	checkpointKeyScheduler = "scheduler_state"
)

// version and repoSlug can be overridden at build time via:
// -ldflags "-X main.version=... -X main.repoSlug=..."
var (
	version  = release.DefaultVersion
	repoSlug = "yreidev/vernier"
)

// application bundles all runtime subsystems for clean lifecycle management and integration testing.
type application struct {
	cfg           *config.Config
	store         *store.Store
	logWriter     *store.LogWriter
	routing       *routing.Manager
	inflight      *inflight.Tracker
	rateLimiter   *ratelimit.Limiter
	sessions      *session.Manager
	cluster       *cluster.Manager
	flowBus       *telemetry.FlowBus
	health        *health.Tracker
	scheduler     *scheduler.Scheduler
	engine        *executor.Engine
	prober        *health.Prober
	syncScheduler *upstreamsync.Scheduler
	updater       *selfupdate.Manager
	adminSrv      *admin.Server
	restartCh     chan int
	router        chi.Router

	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
}

func resolveUpdateRepo(cfg *config.Config) string {
	if cfg != nil && strings.TrimSpace(cfg.UpdateRepo) != "" {
		return strings.TrimSpace(cfg.UpdateRepo)
	}
	return strings.TrimSpace(repoSlug)
}

func resolveSQLitePath(cfg *config.Config) string {
	if cfg == nil || cfg.IsPostgres() {
		return ""
	}
	return cfg.SQLitePath()
}

func buildApplication(ctx context.Context, cfg *config.Config) (*application, error) {
	sqlitePath := resolveSQLitePath(cfg)
	if restored, restoreErr := selfupdate.ApplyPendingRestoreIfNeeded(cfg.DataDir, sqlitePath); restoreErr != nil {
		slog.Error("failed to apply pending sqlite restore before startup", "err", restoreErr)
	} else if restored {
		slog.Warn("applied pending pre-upgrade sqlite backup before opening store", "sqlite_path", sqlitePath)
	}

	st, err := store.OpenFromConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}

	logWriter := store.NewLogWriter(st, store.LogWriterOptions{
		LogRetentionDays: cfg.LogRetentionDays,
		LogMaxRows:       cfg.LogMaxRows,
	})

	routingMgr, err := routing.NewLoadedManager(ctx, st)
	if err != nil {
		_ = logWriter.Close(ctx)
		_ = st.Close()
		return nil, fmt.Errorf("load routing snapshot: %w", err)
	}

	localInflight := inflight.NewTracker()
	localRate := ratelimit.NewLimiter()
	localSession := session.NewManager()
	flowBus := telemetry.NewFlowBus()

	clusterMgr := cluster.NewManager(
		ctx,
		cfg.RedisURL,
		cfg.RedisKeyPrefix,
		cfg.RedisFailOpenTimeout(),
		localInflight,
		localRate,
		localSession,
	)
	clusterMgr.SetEventSink(flowBus.RecordSystemEvent)

	if clusterMgr.ClusterMode() == cluster.ModeRedis && !clusterMgr.RedisHealthy() {
		flowBus.RecordSystemEvent(domain.SystemEvent{
			Level:    "warn",
			Category: "cluster",
			Source:   "redis",
			Message:  "Redis unavailable at startup; running in fail-open local mode",
		})
	}
	flowBus.RecordSystemEvent(domain.SystemEvent{
		Level:    "info",
		Category: "system",
		Source:   "vernier",
		Message:  "Vernier gateway initialized",
		Detail:   fmt.Sprintf("version=%s dialect=%s cluster=%s addr=%s", version, st.Dialect(), clusterMgr.ClusterMode(), cfg.Addr),
	})

	inflightProv := clusterMgr.InflightProvider()
	queueProv := clusterMgr.QueueAcquirer()
	rateProv := clusterMgr.RateLimiter()
	sessionProv := clusterMgr.SessionProvider()

	healthTracker := health.NewTracker()
	sched := scheduler.New(healthTracker, inflightProv, sessionProv)

	restoreCheckpoints(ctx, st, healthTracker, sched)

	engine := executor.NewEngine(executor.EngineDeps{
		Scheduler:    sched,
		Health:       healthTracker,
		Inflight:     inflightProv,
		Session:      sessionProv,
		Routing:      routingMgr,
		RateLimiter:  rateProv,
		Queue:        queueProv,
		FlowObserver: flowBus,
	})

	authMgr, err := admin.NewAuthManager(cfg.AdminPassword, []byte(cfg.SessionSecret), admin.DefaultSessionTTL)
	if err != nil {
		_ = clusterMgr.Close()
		_ = logWriter.Close(ctx)
		_ = st.Close()
		return nil, fmt.Errorf("init admin auth: %w", err)
	}

	adminStore := &adminStoreAdapter{s: st, pool: engine.ClientPool(), flow: flowBus}
	scmaxKeyMaterial := append(append([]byte(nil), cfg.MasterKey...), []byte(":scmax-action")...)
	if len(cfg.MasterKey) == 0 {
		scmaxKeyMaterial = []byte(cfg.SessionSecret + ":scmax-action")
	}
	scmaxHMACSecret := sha256.Sum256(scmaxKeyMaterial)
	notifyDispatcher := notify.NewDispatcher(adminStore, cfg.ServerChanSendKey, scmaxHMACSecret[:], func(ev domain.SystemEvent) {
		flowBus.RecordSystemEvent(ev)
	})
	syncSvc := upstreamsync.NewService(
		adminStore,
		routingMgr,
		upstreamsync.WithEventSink(flowBus.RecordSystemEvent),
		upstreamsync.WithBalanceAlertSink(notifyDispatcher.NotifyBalanceEvents),
	)
	syncSched := upstreamsync.NewScheduler(syncSvc, upstreamsync.DefaultCheckInterval)

	effectiveRepo := resolveUpdateRepo(cfg)
	defaultUpdateChannel := cfg.UpdateChannel
	if cfg.UpdateChannelDefaulted {
		defaultUpdateChannel = ""
	}
	restartCh := make(chan int, 1)
	updateMgr := selfupdate.NewManager(selfupdate.ManagerConfig{
		DataDir:             cfg.DataDir,
		SQLitePath:          sqlitePath,
		CurrentVersion:      version,
		RepoSlug:            effectiveRepo,
		EmbeddedChangelog:   vernier.EmbeddedChangelog,
		DefaultCheckEnabled: cfg.UpdateCheckEnabled,
		DefaultChannel:      defaultUpdateChannel,
		MirrorPrefix:        cfg.UpdateMirrorURL,
		GraceSec:            selfupdate.DefaultGraceSec,
		TriggerRestart: func(exitCode int) {
			select {
			case restartCh <- exitCode:
			default:
			}
		},
		Logger: slog.Default(),
	})

	if notice := updateMgr.ConsumeFreshRollbackEvent(); notice != nil {
		flowBus.RecordSystemEvent(domain.SystemEvent{
			Level:    "warn",
			Category: "system",
			Source:   "selfupdate",
			Message:  fmt.Sprintf("v%s 启动异常，已自动回退至 v%s", notice.FailedVersion, notice.RestoredVersion),
			Detail:   notice.Reason,
		})
	}

	adminSrv := admin.NewServer(admin.Dependencies{
		Version:              version,
		Auth:                 authMgr,
		Store:                adminStore,
		Routing:              routingMgr,
		Scheduler:            sched,
		Health:               healthTracker,
		Inflight:             inflightProv,
		Sessions:             sessionProv,
		RateLimiter:          rateProv,
		Queue:                queueProv,
		FlowObserver:         flowBus,
		Cluster:              clusterMgr,
		GatewayAddr:          cfg.Addr,
		UpstreamOps:          &adminUpstreamOpsAdapter{engine: engine, flow: flowBus},
		UpstreamSync:         syncSvc,
		Notifier:             notifyDispatcher,
		EnvServerChanSendKey: cfg.ServerChanSendKey,
		Updater:              updateMgr,
	})

	ingressHandler := ingress.NewHandler(ingress.Config{
		Routing:              routingMgr,
		Inflight:             inflightProv,
		RateLimiter:          rateProv,
		Executor:             engine,
		RawExecutor:          engine,
		CountTokensForwarder: engine,
		FingerprintExtractor: func(proto domain.Protocol, rawBody []byte) ingress.FingerprintResult {
			chain, estTokens, ext1h, compacted, prevRespID := session.ExtractFingerprint(proto, rawBody)
			return ingress.FingerprintResult{
				ChainFingerprints:    chain,
				EstimatedInputTokens: estTokens,
				ExtendedCache1h:      ext1h,
				ContextCompacted:     compacted,
				PreviousResponseID:   prevRespID,
			}
		},
		OfflineTokenCounter: protocol.CountTokensOffline,
		LogWriter:           &ingressLogWriterAdapter{lw: logWriter},
	})

	root := chi.NewRouter()
	root.Use(middleware.Recoverer)

	root.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":       "ok",
			"service":      "vernier",
			"version":      version,
			"dialect":      st.Dialect(),
			"clusterMode":  clusterMgr.ClusterMode(),
			"redisHealthy": clusterMgr.RedisHealthy(),
		})
	})

	scmaxActionHandler := buildSCMaxActionHandler(scmaxHMACSecret[:], adminStore, syncSvc, routingMgr, flowBus)
	root.Post("/api/scmax/action", scmaxActionHandler)
	root.Get("/api/scmax/action", scmaxActionHandler)

	ingressHandler.Mount(root)
	root.Mount("/api/admin", adminSrv.Handler())

	spa := webembed.SPAHandler()
	root.Handle("/*", spa)

	rawProbeFn := engine.HealthProbeFunc()
	observedProbeFn := func(pCtx context.Context, upstream *domain.Upstream, key *domain.UpstreamKey, model string) (bool, float64, error) {
		ok, latencyMs, probeErr := rawProbeFn(pCtx, upstream, key, model)
		if upstream != nil && key != nil {
			lvl := "info"
			msg := fmt.Sprintf("Self-healing probe recovered (%s, %.0fms)", model, latencyMs)
			detail := ""
			if !ok {
				lvl = "warn"
				msg = fmt.Sprintf("Self-healing probe failed (%s)", model)
				if probeErr != nil {
					detail = probeErr.Error()
				}
			}
			flowBus.RecordSystemEvent(domain.SystemEvent{
				Level:    lvl,
				Category: "probe",
				Source:   upstream.Name + "/" + key.Name,
				Message:  msg,
				Detail:   detail,
			})
		}
		return ok, latencyMs, probeErr
	}
	prober := health.NewProber(healthTracker, routingMgr.FindUpstreamKey, observedProbeFn, health.DefaultProbeInterval)

	return &application{
		cfg:           cfg,
		store:         st,
		logWriter:     logWriter,
		routing:       routingMgr,
		inflight:      localInflight,
		rateLimiter:   localRate,
		sessions:      localSession,
		cluster:       clusterMgr,
		flowBus:       flowBus,
		health:        healthTracker,
		scheduler:     sched,
		engine:        engine,
		prober:        prober,
		syncScheduler: syncSched,
		updater:       updateMgr,
		adminSrv:      adminSrv,
		restartCh:     restartCh,
		router:        root,
	}, nil
}

func (a *application) startBackground() {
	bgCtx, cancel := context.WithCancel(context.Background())
	a.bgCancel = cancel

	// Periodic runtime checkpoint persistence (default 30s).
	interval := a.cfg.CheckpointInterval()
	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-ticker.C:
				saveCtx, saveCancel := context.WithTimeout(context.Background(), 10*time.Second)
				saveCheckpoints(saveCtx, a.store, a.health, a.scheduler)
				saveCancel()
			}
		}
	}()

	// Background self-healing active probe loop for cooled/ejected keys.
	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		a.prober.Start(bgCtx)
	}()

	// Background periodic upstream ratio & New-API managed group sync loop (1m check interval).
	if a.syncScheduler != nil {
		a.bgWG.Add(1)
		go func() {
			defer a.bgWG.Done()
			a.syncScheduler.Start(bgCtx)
		}()
	}

	// Background periodic remote release version check loop (30s initial delay, then every 6h).
	if a.updater != nil {
		a.bgWG.Add(1)
		go func() {
			defer a.bgWG.Done()
			a.updater.StartBackgroundCheck(bgCtx)
		}()
	}

	// Distributed routing snapshot reload subscriber (no-op in standalone mode).
	if a.cluster != nil {
		a.cluster.SubscribeRoutingReload(bgCtx, func() {
			reloadCtx, reloadCancel := context.WithTimeout(bgCtx, 5*time.Second)
			defer reloadCancel()
			if err := a.routing.Reload(reloadCtx); err != nil {
				slog.Warn("cluster routing reload failed", "err", err)
				if a.flowBus != nil {
					a.flowBus.RecordSystemEvent(domain.SystemEvent{
						Level:    "warn",
						Category: "cluster",
						Source:   "pubsub",
						Message:  "Peer routing snapshot reload failed",
						Detail:   err.Error(),
					})
				}
				return
			}
			if a.flowBus != nil {
				a.flowBus.RecordSystemEvent(domain.SystemEvent{
					Level:    "info",
					Category: "cluster",
					Source:   "pubsub",
					Message:  "Reloaded routing snapshot from cluster notification",
				})
			}
		})
	}
}

func (a *application) shutdown(ctx context.Context) error {
	if a.bgCancel != nil {
		a.bgCancel()
	}
	a.bgWG.Wait()

	var firstErr error
	if a.logWriter != nil {
		if err := a.logWriter.Close(ctx); err != nil {
			slog.Error("failed to drain request log writer", "err", err)
			firstErr = err
		}
	}

	saveCheckpoints(ctx, a.store, a.health, a.scheduler)

	if a.cluster != nil {
		if err := a.cluster.Close(); err != nil {
			slog.Warn("failed to close cluster Redis client", "err", err)
		}
	}
	if a.engine != nil && a.engine.ClientPool() != nil {
		a.engine.ClientPool().CloseIdleConnections()
	}
	if a.store != nil {
		if err := a.store.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func restoreCheckpoints(ctx context.Context, st *store.Store, healthTracker domain.HealthProvider, sched domain.SchedulerProvider) {
	if data, err := st.LoadCheckpoint(ctx, checkpointKeyHealth); err == nil && len(data) > 0 {
		if restoreErr := healthTracker.RestoreBytes(data); restoreErr != nil {
			slog.Warn("failed to restore health checkpoint; starting fresh", "err", restoreErr)
		} else {
			slog.Info("restored runtime checkpoint", "key", checkpointKeyHealth, "bytes", len(data))
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Warn("failed to load health checkpoint", "err", err)
	}

	if data, err := st.LoadCheckpoint(ctx, checkpointKeyScheduler); err == nil && len(data) > 0 {
		if restoreErr := sched.RestoreBytes(data); restoreErr != nil {
			slog.Warn("failed to restore scheduler checkpoint; starting fresh", "err", restoreErr)
		} else {
			slog.Info("restored runtime checkpoint", "key", checkpointKeyScheduler, "bytes", len(data))
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Warn("failed to load scheduler checkpoint", "err", err)
	}
}

func saveCheckpoints(ctx context.Context, st *store.Store, healthTracker domain.HealthProvider, sched domain.SchedulerProvider) {
	if st == nil {
		return
	}
	if healthTracker != nil {
		if snap, err := healthTracker.SnapshotBytes(); err != nil {
			slog.Warn("failed to snapshot health state", "err", err)
		} else if len(snap) > 0 {
			if err := st.SaveCheckpoint(ctx, checkpointKeyHealth, snap); err != nil {
				slog.Warn("failed to persist health checkpoint", "err", err)
			}
		}
	}
	if sched != nil {
		if snap, err := sched.SnapshotBytes(); err != nil {
			slog.Warn("failed to snapshot scheduler state", "err", err)
		} else if len(snap) > 0 {
			if err := st.SaveCheckpoint(ctx, checkpointKeyScheduler, snap); err != nil {
				slog.Warn("failed to persist scheduler checkpoint", "err", err)
			}
		}
	}
}

type selfTestResponseRecorder struct {
	header http.Header
	body   bytes.Buffer
	code   int
}

func (r *selfTestResponseRecorder) Header() http.Header {
	if r.header == nil {
		r.header = make(http.Header)
	}
	return r.header
}

func (r *selfTestResponseRecorder) Write(p []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(p)
}

func (r *selfTestResponseRecorder) WriteHeader(statusCode int) {
	r.code = statusCode
}

func runSelfTest() error {
	// 1. Verify embedded SPA frontend handler serves a non-empty HTML index.
	spa := webembed.SPAHandler()
	if spa == nil {
		return errors.New("embedded web SPA handler is nil")
	}
	req, err := http.NewRequest(http.MethodGet, "/", nil)
	if err != nil {
		return fmt.Errorf("create self-test request: %w", err)
	}
	rec := &selfTestResponseRecorder{}
	spa.ServeHTTP(rec, req)
	if rec.code != http.StatusOK || rec.body.Len() == 0 {
		return fmt.Errorf("embedded frontend index check failed: status=%d bytes=%d", rec.code, rec.body.Len())
	}
	if ct := strings.ToLower(rec.Header().Get("Content-Type")); !strings.Contains(ct, "text/html") {
		return fmt.Errorf("embedded frontend index unexpected content-type %q", ct)
	}

	// 2. Verify embedded CHANGELOG parses cleanly and includes current version (unless dev-overridden).
	releases := release.ParseChangelog(vernier.EmbeddedChangelog)
	if len(releases) == 0 {
		return errors.New("embedded CHANGELOG.md contains no valid release entries")
	}
	if release.Valid(version) && version == release.DefaultVersion {
		matched := false
		for _, r := range releases {
			if r.Version == version {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("embedded CHANGELOG.md is missing entry for version %s", version)
		}
	}

	// 3. Verify SQLite driver and all Goose migrations + default seeding in an isolated temp directory.
	tmpDir, err := os.MkdirTemp("", "vernier-selftest-*")
	if err != nil {
		return fmt.Errorf("create self-test temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	testCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	st, err := store.Open(testCtx, store.Options{
		SQLitePath: filepath.Join(tmpDir, "selftest.db"),
		MasterKey:  bytes.Repeat([]byte{0x42}, 32),
	})
	if err != nil {
		return fmt.Errorf("sqlite migration self-test failed: %w", err)
	}
	groups, listErr := st.ListRouteGroups(testCtx)
	closeErr := st.Close()
	if listErr != nil {
		return fmt.Errorf("sqlite query self-test failed: %w", listErr)
	}
	if len(groups) == 0 {
		return errors.New("sqlite self-test expected seeded default route group")
	}
	if closeErr != nil {
		return fmt.Errorf("sqlite close self-test failed: %w", closeErr)
	}
	return nil
}

func runUpdateStatus(cfg *config.Config, out io.Writer) error {
	manifest, err := selfupdate.LoadManifest(cfg.DataDir)
	if err != nil {
		return err
	}
	supported, unsupportedReason := selfupdate.SupportedPlatform()
	if supported && cfg.SafeMode {
		supported = false
		unsupportedReason = "VERNIER_SAFE_MODE=1 is active"
	}
	effectiveRepo := resolveUpdateRepo(cfg)
	if supported && effectiveRepo == "" {
		supported = false
		unsupportedReason = "update repository is not configured (set UPDATE_REPO)"
	}

	runningVer := version
	if manifest.ActiveVersion != "" {
		runningVer = manifest.ActiveVersion
	}
	summary := map[string]any{
		"version":               version,
		"dataDir":               cfg.DataDir,
		"updateRepo":            effectiveRepo,
		"updateCheckEnabled":    selfupdate.EffectiveCheckEnabled(manifest, cfg.UpdateCheckEnabled),
		"updateChannel":         selfupdate.EffectiveChannel(manifest, cfg.UpdateChannel),
		"safeMode":              cfg.SafeMode,
		"supported":             supported,
		"unsupportedReason":     unsupportedReason,
		"activeVersion":         manifest.ActiveVersion,
		"previousStableVersion": manifest.PreviousStableVersion,
		"pendingRestoreBackup":  manifest.PendingRestoreBackup,
		"slots":                 manifest.Slots,
		"rolledBack":            manifest.RolledBack,
		"rollbackTargets":       selfupdate.BuildRollbackTargets(cfg.DataDir, version, runningVer, manifest),
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(summary)
}

func main() {
	fs := flag.NewFlagSet("vernier", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	showVersion := fs.Bool("version", false, "print Vernier version and exit")
	selfTest := fs.Bool("self-test", false, "run embedded asset, changelog, and SQLite migration self-test and exit")
	rollbackFlag := fs.Bool("rollback", false, "roll back to previous stable slot, base binary, or explicit version")
	rollbackTo := fs.String("to", "", "rollback target version (previous, base, or X.Y.Z)")
	rollbackTarget := fs.String("rollback-target", "", "alias for --to: rollback target (previous, base, or X.Y.Z)")
	restoreDB := fs.Bool("restore-db", false, "restore pre-upgrade SQLite snapshot when rolling back")
	updateStatus := fs.Bool("update-status", false, "print current self-update manifest and slot status as JSON and exit")

	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(2)
	}

	if *showVersion {
		fmt.Println(version)
		return
	}

	if *selfTest {
		if err := runSelfTest(); err != nil {
			fmt.Fprintf(os.Stderr, "vernier self-test failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("vernier self-test ok version=%s\n", version)
		return
	}

	if *rollbackFlag {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "vernier rollback failed: load config: %v\n", err)
			os.Exit(1)
		}
		target := strings.TrimSpace(*rollbackTarget)
		if target == "" {
			target = strings.TrimSpace(*rollbackTo)
		}
		if target == "" {
			target = "previous"
		}
		res, err := selfupdate.RunCLIRollback(cfg.DataDir, resolveSQLitePath(cfg), target, *restoreDB)
		if err != nil {
			fmt.Fprintf(os.Stderr, "vernier rollback failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("vernier rollback ok: %s (db_restored=%v db_restore_queued=%v signaled_supervisor=%v)\n",
			res.Message, res.DatabaseRestored, res.DatabaseRestoreQueued, res.SignaledSupervisor)
		return
	}

	if *updateStatus {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "vernier update-status failed: load config: %v\n", err)
			os.Exit(1)
		}
		if err := runUpdateStatus(cfg, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "vernier update-status failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "err", err)
		os.Exit(1)
	}

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	supCfg := selfupdate.SupervisorConfig{
		DataDir:     cfg.DataDir,
		BaseVersion: version,
		ListenAddr:  cfg.Addr,
		SQLitePath:  resolveSQLitePath(cfg),
		ChildArgs:   os.Args[1:],
		Logger:      logger,
	}
	if !cfg.SafeMode && selfupdate.ShouldSupervise(supCfg) {
		slog.Info("entering Vernier watchdog supervisor mode",
			"base_version", version,
			"data_dir", cfg.DataDir,
			"listen_addr", cfg.Addr,
		)
		if err := selfupdate.RunSupervisor(sigCtx, supCfg); err != nil {
			slog.Error("watchdog supervisor exited with error", "err", err)
			os.Exit(1)
		}
		slog.Info("Vernier watchdog supervisor stopped cleanly")
		return
	}

	// Automatically tune GOMEMLIMIT to Linux cgroup (or host system fallback) memory limit.
	if limit, err := memlimit.Set(
		memlimit.WithRatio(0.9),
		memlimit.WithProvider(memlimit.ApplyFallback(memlimit.FromCgroup, memlimit.FromSystem)),
		memlimit.WithLogger(logger),
	); err != nil {
		slog.Warn("automemlimit skipped", "err", err)
	} else {
		slog.Info("configured GOMEMLIMIT", "bytes", limit)
	}

	initCtx, initCancel := context.WithTimeout(context.Background(), 30*time.Second)
	app, err := buildApplication(initCtx, cfg)
	initCancel()
	if err != nil {
		slog.Error("failed to initialize Vernier", "err", err)
		os.Exit(1)
	}
	app.startBackground()

	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           app.router,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout is intentionally 0 to allow long-lived SSE LLM streams.
	}
	if app.adminSrv != nil {
		httpSrv.RegisterOnShutdown(app.adminSrv.Shutdown)
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("Vernier server listening",
			"addr", cfg.Addr,
			"dialect", app.store.Dialect(),
			"cluster_mode", app.cluster.ClusterMode(),
			"redis_healthy", app.cluster.RedisHealthy(),
			"version", version,
			"supervised", os.Getenv(selfupdate.EnvSupervised) == "1",
			"checkpoint_interval", cfg.CheckpointInterval().String(),
		)
		if serveErr := httpSrv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	var restartCode int
	select {
	case <-sigCtx.Done():
		slog.Info("shutdown signal received; draining active requests and flushing checkpoints")
	case code := <-app.restartCh:
		restartCode = code
		slog.Info("self-update restart requested; draining active requests and flushing checkpoints", "exit_code", code)
	case serveErr := <-errCh:
		if serveErr != nil {
			slog.Error("HTTP server exited with error", "err", serveErr)
		}
	}

	httpShutdownTimeout := 20 * time.Second
	if restartCode != 0 {
		httpShutdownTimeout = time.Duration(selfupdate.DefaultGraceSec) * time.Second
	}
	if app.adminSrv != nil {
		app.adminSrv.Shutdown()
	}
	httpShutdownCtx, httpShutdownCancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
	if err := httpSrv.Shutdown(httpShutdownCtx); err != nil {
		slog.Error("HTTP server graceful shutdown error; forcing close", "err", err)
		_ = httpSrv.Close()
	}
	httpShutdownCancel()

	appShutdownCtx, appShutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	err = app.shutdown(appShutdownCtx)
	appShutdownCancel()
	if err != nil {
		slog.Error("Vernier shutdown error", "err", err)
		if restartCode == 0 {
			os.Exit(1)
		}
	}

	if restartCode != 0 {
		if os.Getenv(selfupdate.EnvSupervised) == "1" {
			slog.Info("exiting supervised child for watchdog version switch", "exit_code", restartCode)
			os.Exit(restartCode)
		}
		slog.Info("re-execing base binary to enter watchdog supervisor mode")
		if reexecErr := app.updater.ReexecBase(); reexecErr != nil {
			slog.Error("failed to re-exec base binary", "err", reexecErr)
			os.Exit(1)
		}
		return
	}

	slog.Info("Vernier stopped cleanly")
}

func buildSCMaxActionHandler(
	hmacSecret []byte,
	adminStore *adminStoreAdapter,
	syncSvc *upstreamsync.Service,
	routingMgr domain.RoutingProvider,
	flowBus domain.FlowObserver,
) http.HandlerFunc {
	writeJSON := func(w http.ResponseWriter, status int, payload map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(payload)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		action, targetID, err := notify.VerifyActionRequest(hmacSecret, r.URL.Query(), time.Now())
		if err != nil {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"ok":      false,
				"message": "invalid or expired action signature",
			})
			return
		}
		switch action {
		case notify.ActionRecheckBalances:
			if syncSvc == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"ok":      false,
					"message": "balance sync service unavailable",
				})
				return
			}
			res, err := syncSvc.CheckAllUpstreamsBalance(r.Context())
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"ok":      false,
					"message": err.Error(),
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":               true,
				"checkedUpstreams": res.CheckedUpstreams,
				"checkedKeys":      res.CheckedKeys,
				"errors":           res.Errors,
				"message":          fmt.Sprintf("已复检 %d 个渠道 / %d 把密钥", res.CheckedUpstreams, res.CheckedKeys),
			})

		case notify.ActionDisableKey:
			cleanID := strings.TrimSpace(targetID)
			if cleanID == "" || adminStore == nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"ok":      false,
					"message": "missing target key id",
				})
				return
			}
			if err := adminStore.SetUpstreamKeyEnabled(r.Context(), cleanID, false); err != nil {
				status := http.StatusInternalServerError
				if errors.Is(err, admin.ErrNotFound) {
					status = http.StatusNotFound
				}
				writeJSON(w, status, map[string]any{
					"ok":      false,
					"message": err.Error(),
				})
				return
			}
			if routingMgr != nil {
				_ = routingMgr.Reload(r.Context())
			}
			if flowBus != nil {
				flowBus.RecordSystemEvent(domain.SystemEvent{
					ID:        domain.NewID("ev_scmax"),
					Timestamp: time.Now().UTC(),
					Level:     "warn",
					Category:  "sync",
					Source:    "scmax_action",
					Message:   "已通过 Server酱 Max 快捷操作禁用密钥",
					Detail:    cleanID,
				})
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"keyId":   cleanID,
				"message": "已禁用目标上游密钥",
			})

		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":      false,
				"message": "unsupported action",
			})
		}
	}
}
