// Command server runs the face recognition HTTP service.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/api"
	authpkg "github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/bootstrap"
	"github.com/LinuxSuRen/face-recognition-server/internal/config"
	"github.com/LinuxSuRen/face-recognition-server/internal/desktop"
	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	_ "github.com/LinuxSuRen/face-recognition-server/internal/engine/onnxrt" // registers the CGO backend when built with cgo
	"github.com/LinuxSuRen/face-recognition-server/internal/fleet"
	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
	"github.com/LinuxSuRen/face-recognition-server/internal/models"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
	"github.com/LinuxSuRen/face-recognition-server/internal/rtsp"
	"github.com/LinuxSuRen/face-recognition-server/internal/screenlock"
	"github.com/LinuxSuRen/face-recognition-server/internal/secureweb"
	"github.com/LinuxSuRen/face-recognition-server/internal/service"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// version is injected at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	// Service-management subcommands must be handled before config.Load and
	// flag parsing so they do not start a second server by accident.
	if handled, err := service.Dispatch(os.Args[1:]); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, "服务命令失败:", err)
			os.Exit(1)
		}
		return
	}

	cfg := config.Load()
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	faceStore, err := store.Open(cfg.DBPath)
	if err != nil {
		logger.Error("[server] opening database failed", "error", err)
		os.Exit(1)
	}
	defer faceStore.Close()

	engineOptions := engine.Options{
		DetectorPath:       filepath.Join(cfg.ModelsDir, models.DetectorFile),
		RecognizerPath:     filepath.Join(cfg.ModelsDir, models.RecognizerFile),
		EyeStatePath:       filepath.Join(cfg.ModelsDir, models.EyeStateFile),
		PersonDetectorPath: filepath.Join(cfg.ModelsDir, models.PersonDetectorFile),
		PersonReidPath:     filepath.Join(cfg.ModelsDir, models.PersonReidFile),
	}
	faceEngine, err := engine.New(engineOptions)
	engineReason := ""
	if err != nil {
		// Degraded mode: the UI and profile management stay available.
		engineReason = classifyEngineError(err)
		logger.Warn("[server] inference engine unavailable",
			"reason", engineReason, "error", err)
	} else {
		logger.Info("[server] inference engine ready",
			"model_version", faceEngine.ModelVersion())
	}
	// the holder lets a background model download light the engine up later
	// without restarting the process
	engineHolder := engine.NewHolder(faceEngine, engineReason)
	if faceEngine != nil {
		defer engineHolder.Close()
	}

	// Model download is a background job: the server starts immediately and
	// the UI follows progress through the downloader.
	downloader := models.NewDownloader(cfg.ModelsDir, logger)
	if cfg.ModelsAutoDownload {
		if snapshot := downloader.Snapshot(); snapshot.Status != models.StatusReady {
			downloader.Start(ctx)
			go func() {
				<-downloader.Done()
				if snapshot := downloader.Snapshot(); snapshot.Status == models.StatusReady {
					logger.Info("[models] download finished", "dir", cfg.ModelsDir)
					if !engineHolder.Available() && engineReason == "models_missing" {
						reloaded, reloadErr := engine.New(engineOptions)
						if reloadErr != nil {
							logger.Warn("[server] engine still unavailable after model download",
								"reason", classifyEngineError(reloadErr), "error", reloadErr)
						} else {
							engineHolder.Set(reloaded, "")
							logger.Info("[server] inference engine ready after model download",
								"model_version", reloaded.ModelVersion())
						}
					}
				} else {
					logger.Warn("[models] download finished with errors", "error", snapshot.Error)
				}
			}()
		}
	} else {
		downloader.Disable()
		logger.Warn("[server] model auto download disabled", "dir", cfg.ModelsDir)
	}

	rtspManager := rtsp.NewManager(4)
	defer rtspManager.StopAll()

	authEnabled := config.LoadAuthEnabled()
	agentPath := os.Getenv(desktop.EnvAgents)
	if agentPath != "" && !authEnabled {
		logger.Error("[server] desktop agents require session authentication")
		os.Exit(1)
	}
	agents, err := desktop.Load(agentPath)
	if err != nil {
		logger.Error("[server] invalid desktop agent configuration", "error", err)
		os.Exit(1)
	}
	defer agents.Close()
	guardManager := newGuardManager(logger, faceStore, engineHolder, cfg, agents)
	defer guardManager.Stop()
	guardSettings := guardManager.Settings()
	if guardSettings.Enabled {
		if err := guardManager.Start(); err != nil {
			logger.Warn("[server] screen guard failed to start", "reason", err.Error())
		} else {
			logger.Info("[server] screen guard started",
				"source", guardSettings.Source, "locker", guardManager.Status().Locker)
		}
	}

	// platform auth: bootstrap the admin account on first boot
	if authEnabled {
		if count, err := faceStore.CountUsers(ctx); err == nil && count == 0 {
			issueAdminCredential(ctx, faceStore, cfg, logger)
		}
	}

	// The fleet listener is togglable from the UI. The database stores the
	// effective configuration; the environment variables bootstrap the first
	// run and stay in effect until an admin saves a configuration in the UI.
	fleetCfg := fleet.LoadSettings(ctx, faceStore)
	if fleetCfg.Addr == "" {
		if addr := os.Getenv("FACE_RECOGNITION_FLEET_ADDR"); addr != "" {
			fleetCfg.Addr = addr
			fleetCfg.Hosts = os.Getenv("FACE_RECOGNITION_FLEET_HOSTS")
			fleetCfg.Enabled = true
		}
	}
	fleetMgr := fleet.NewManager(ctx, cfg.DBPath+".fleet", faceStore, engineHolder, cfg.KnownThreshold)
	if fleetCfg.Enabled {
		if !authEnabled {
			logger.Error("[fleet] session authentication required")
			os.Exit(1)
		}
		if err := fleetMgr.Configure(fleetCfg); err != nil {
			logger.Error("[fleet] start failed", "error", err)
			os.Exit(1)
		}
	}
	defer fleetMgr.Close()
	secure := secureweb.New(cfg.DBPath+".https", logger)
	server := &http.Server{
		Addr: cfg.Addr,
		Handler: api.NewRouter(api.Deps{
			HTTPS:       secure,
			Config:      cfg,
			Logger:      logger,
			Store:       faceStore,
			Engine:      engineHolder,
			EngineError: engineReason,
			Models:      downloader,
			RTSP:        rtspManager,
			Guard:       guardManager,
			Fleet:       fleetMgr,
			AuthEnabled: authEnabled,
			OIDC:        config.LoadOIDC(),
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	api.SetVersion(version)

	listener, err := listenWithDrift(cfg.Addr, logger)
	if err != nil {
		logger.Error("[server] cannot listen", "addr", cfg.Addr, "error", err)
		os.Exit(1)
	}

	if err := secure.Start(ctx, cfg.Addr, server.Handler); err != nil {
		logger.Warn("[server] HTTPS not active; HTTP recovery available", "error", err)
	} else if status := secure.Status(); status.Active {
		logger.Info("[server] HTTPS listening", "port", status.Port, "keep_http", status.KeepHTTP)
	}
	errCh := make(chan error, 1)
	go func() {
		logger.Info("[server] listening", "addr", listener.Addr().String())
		errCh <- server.Serve(listener)
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("[server] exited with failure", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := secure.Close(shutdownCtx); err != nil {
		logger.Warn("[server] HTTPS shutdown failed", "error", err)
	}
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("[server] graceful shutdown failed", "error", err)
	}
	logger.Info("[server] stopped")
}

// newGuardManager wires the screen guard to the face engine, the face
// registry (audit trail) and the platform lock command.
func newGuardManager(logger *slog.Logger, faces *store.Store, faceEngine engine.Engine,
	cfg config.Config, agents desktop.Agents) *guard.Manager {
	locker, err := screenlock.Detect()
	if err != nil {
		logger.Warn("[server] screen lock mechanism unavailable", "reason", err.Error())
	}
	waker, err := screenlock.DetectWaker()
	if err != nil {
		logger.Warn("[server] display wake mechanism unavailable", "reason", err.Error())
	}
	eyesOpenSupported := false
	if provider, ok := faceEngine.(engine.EyeStateProvider); ok {
		eyesOpenSupported = provider.EyesOpenSupported()
	}
	settings := guard.LoadSettings(context.Background(), faces)
	// repair a stuck UVC color pipeline at service start, not only when a
	// stream starts: a frozen white balance turns every camera frame green
	if guard.RefreshCameraColor(settings.Source) {
		logger.Info("[server] refreshed camera color controls", "source", settings.Source)
	}
	return guard.New(guard.Options{
		Agents:   agents,
		Logger:   logger,
		Settings: settings,
		Analyzer: guard.NewFaceAnalyzer(faceEngine, faces, recognizer.Thresholds{
			Known:   cfg.KnownThreshold,
			Unknown: cfg.UnknownThreshold,
		}, screenlock.DetectIdle()),
		Locker:            locker,
		Waker:             waker,
		EyesOpenSupported: eyesOpenSupported,
		EngineReady: func() bool {
			if holder, ok := faceEngine.(*engine.Holder); ok {
				return holder.Available()
			}
			return faceEngine != nil
		},
		RecordEvent: func(ctx context.Context, event guard.Event) error {
			_, recordErr := faces.CreateGuardEvent(ctx, store.GuardEventInput{
				Kind:           event.Kind,
				Reason:         event.Reason,
				KnownCount:     event.KnownCount,
				UnknownCount:   event.UnknownCount,
				BestSimilarity: event.BestSimilarity,
				Image:          event.Image,
				ImageMimeType:  event.ImageMimeType,
			})
			return recordErr
		},
	})
}

// issueAdminCredential seeds the first administrator. The password is taken
// from FACE_RECOGNITION_ADMIN_PASSWORD or generated; a generated one is printed
// exactly once and stored in a 0600 file beside the database so an operator who
// missed the console can still find it. The file is deleted as soon as the
// password is changed (see the users PATCH handler), which ends the credential's
// lifetime; later boots stay silent because the database already has the admin.
func issueAdminCredential(ctx context.Context, faces *store.Store, cfg config.Config, logger *slog.Logger) {
	password := config.AdminPasswordOverride()
	generated := password == ""
	if generated {
		randomPassword, err := bootstrap.GeneratePassword()
		if err != nil {
			// fail closed: seeding a guessable password would be worse than
			// leaving the platform without an administrator
			logger.Error("[server] generating the initial admin password failed", "error", err)
			return
		}
		password = randomPassword
	}
	hash, err := authpkg.HashPassword(password)
	if err != nil {
		logger.Error("[server] hashing the initial admin password failed", "error", err)
		return
	}
	if _, err := faces.CreateUser(ctx, bootstrap.AdminUsername, "管理员", hash, authpkg.AdminRole, true); err != nil {
		logger.Error("[server] creating the bootstrap admin failed", "error", err)
		return
	}

	credentialPath := ""
	if generated {
		var fileErr error
		credentialPath, fileErr = bootstrap.WritePasswordFile(cfg.DBPath, password)
		if fileErr != nil {
			logger.Warn("[server] persisting the initial admin password failed",
				"error", fileErr, "recover_from", "the console output below")
		}
	}
	logger.Info("[server] bootstrap admin account created",
		"username", bootstrap.AdminUsername, "password_file", credentialPath)

	passwordLine := password
	if !generated {
		passwordLine = "见 FACE_RECOGNITION_ADMIN_PASSWORD"
	}
	fileLine := credentialPath
	if fileLine == "" {
		fileLine = "未写入（环境变量或写入失败，见上方日志）"
	}
	fmt.Fprintf(os.Stdout, `
====================================================
 初始管理员已创建
 账号：admin
 密码：%s
 请立即登录并修改密码；修改后密码文件将自动删除
 密码文件：%s
====================================================
`, passwordLine, fileLine)
}

// classifyEngineError maps an engine startup failure to the stable reason
// codes surfaced on /healthz and in the UI.
func classifyEngineError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, engine.ErrEngineUnavailable):
		return "no_cgo_build"
	case errors.Is(err, os.ErrNotExist):
		return "models_missing"
	case strings.Contains(err.Error(), "initializing onnxruntime"):
		return "ort_library_failed"
	default:
		return "engine_start_failed"
	}
}

// listenWithDrift binds addr. When exactly its port is already in use the
// listener drifts to an OS-assigned free port on the same host instead of
// aborting, and the fallback is logged; any other bind error (permission,
// bad address) is returned unchanged so misconfiguration stays visible.
func listenWithDrift(addr string, logger *slog.Logger) (net.Listener, error) {
	listener, err := net.Listen("tcp", addr)
	if err == nil {
		return listener, nil
	}
	if !isAddrInUse(err) {
		return nil, err
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		host = ""
	}
	fallback, fallbackErr := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if fallbackErr != nil {
		return nil, err // the conflict is the interesting failure
	}
	logger.Warn("[server] configured port is busy, drifting to a free port",
		"configured", addr, "actual", fallback.Addr().String())
	return fallback, nil
}

// isAddrInUse reports a "port already taken" bind error. On Unix this is
// EADDRINUSE; Windows WinSock reports WSAEADDRINUSE (10048), whose numeric
// value differs from syscall.EADDRINUSE on that platform.
func isAddrInUse(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return runtime.GOOS == "windows" && errno == 10048 // WSAEADDRINUSE
	}
	return false
}
