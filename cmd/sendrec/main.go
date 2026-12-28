package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	// The Alpine images ship no zoneinfo; the staff preview dates recordings in the clinic's zone.
	_ "time/tzdata"

	"github.com/sendrec/sendrec/internal/database"
	"github.com/sendrec/sendrec/internal/email"
	"github.com/sendrec/sendrec/internal/httputil"
	"github.com/sendrec/sendrec/internal/mpd"
	"github.com/sendrec/sendrec/internal/mpdevents"
	"github.com/sendrec/sendrec/internal/plans"
	"github.com/sendrec/sendrec/internal/ratelimit"
	"github.com/sendrec/sendrec/internal/readiness"
	"github.com/sendrec/sendrec/internal/server"
	slackpkg "github.com/sendrec/sendrec/internal/slack"
	"github.com/sendrec/sendrec/internal/storage"
	"github.com/sendrec/sendrec/internal/video"
	webhookpkg "github.com/sendrec/sendrec/internal/webhook"
	"github.com/sendrec/sendrec/web"
)

var version = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	port := getEnv("PORT", "8080")

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}

	migrationMode := getEnv("MIGRATIONS_MODE", "auto")
	if migrationMode != "auto" && migrationMode != "only" && migrationMode != "skip" {
		log.Fatal("invalid MIGRATIONS_MODE")
	}
	jwtSecret := os.Getenv("JWT_SECRET")
	if jwtSecret == "" && migrationMode != "only" {
		log.Fatal("JWT_SECRET is required")
	}

	// Only believe X-Forwarded-For when a reverse proxy actually sets it —
	// otherwise any client can forge it and mint a fresh rate-limit bucket
	// per request. Set TRUSTED_PROXY=true when running behind Caddy/Traefik.
	httputil.TrustProxyHeaders = getEnv("TRUSTED_PROXY", "false") == "true"

	// Rate limiting is on by default; disable only in test/e2e stacks, where the
	// whole suite hits from one IP and would otherwise throttle itself.
	ratelimit.Enabled = getEnv("RATE_LIMIT_ENABLED", "true") == "true"

	// User-configured webhooks may not reach loopback or private ranges unless
	// a developer explicitly opts in to point one at their own machine.
	webhookpkg.AllowPrivateTargets = getEnv("WEBHOOK_ALLOW_PRIVATE_TARGETS", "false") == "true"

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	db, err := database.Connect(ctx, databaseURL)
	if err != nil {
		log.Fatalf("database connection failed: %v", err)
	}
	defer db.Close()

	if migrationMode != "skip" {
		if err := db.Migrate(databaseURL); err != nil {
			log.Fatal("database migration failed")
		}
		slog.Info("database migrations applied")
	}
	if migrationMode == "only" {
		return
	}
	managedMode := strictBool("MPD_MANAGED_MODE", false)
	optionalWorkers := strictBool("OPTIONAL_WORKERS_ENABLED", !managedMode)
	legacyWebhooks := strictBool("LEGACY_WEBHOOKS_ENABLED", !managedMode)
	if managedMode && (optionalWorkers || legacyWebhooks || strictBool("AI_ENABLED", false)) {
		log.Fatal("managed mode requires optional sending workers and AI disabled")
	}

	store, err := storage.New(ctx, storage.Config{
		Endpoint:       getEnv("S3_ENDPOINT", "http://localhost:3900"),
		PublicEndpoint: os.Getenv("S3_PUBLIC_ENDPOINT"),
		Bucket:         getEnv("S3_BUCKET", "sendrec"),
		AccessKey:      os.Getenv("S3_ACCESS_KEY"),
		SecretKey:      os.Getenv("S3_SECRET_KEY"),
		Region:         getEnv("S3_REGION", "eu-central-1"),
		MaxUploadBytes: getEnvInt64("MAX_UPLOAD_BYTES", 500*1024*1024),
	})
	if err != nil {
		log.Fatalf("storage initialization failed: %v", err)
	}

	if err := store.EnsureBucket(ctx); err != nil {
		log.Fatalf("storage bucket check failed: %v", err)
	}

	baseURL := getEnv("BASE_URL", "http://localhost:8080")

	// Browsers upload straight to the bucket, so it needs CORS for this origin.
	// Not fatal: some providers manage CORS elsewhere.
	if err := store.EnsureCORS(ctx, strings.TrimRight(baseURL, "/")); err != nil {
		slog.Warn("storage CORS not set; browser uploads will fail unless the bucket allows "+baseURL, "error", err)
	}

	slog.Info("storage bucket ready")

	var webFS fs.FS
	if sub, err := fs.Sub(web.DistFS, "dist"); err == nil {
		webFS = sub
		slog.Info("embedded frontend loaded")
	} else {
		slog.Info("no embedded frontend found, SPA serving disabled")
	}

	emailClient := email.New(email.Config{
		BaseURL:                    os.Getenv("LISTMONK_URL"),
		Username:                   getEnv("LISTMONK_USER", "admin"),
		Password:                   os.Getenv("LISTMONK_PASSWORD"),
		TemplateID:                 int(getEnvInt64("LISTMONK_TEMPLATE_ID", 0)),
		CommentTemplateID:          int(getEnvInt64("LISTMONK_COMMENT_TEMPLATE_ID", 0)),
		ViewTemplateID:             int(getEnvInt64("LISTMONK_VIEW_TEMPLATE_ID", 0)),
		ConfirmTemplateID:          int(getEnvInt64("LISTMONK_CONFIRM_TEMPLATE_ID", 0)),
		WelcomeTemplateID:          int(getEnvInt64("LISTMONK_WELCOME_TEMPLATE_ID", 0)),
		OnboardingDay2TemplateID:   int(getEnvInt64("LISTMONK_ONBOARDING_DAY2_TEMPLATE_ID", 0)),
		OnboardingDay7TemplateID:   int(getEnvInt64("LISTMONK_ONBOARDING_DAY7_TEMPLATE_ID", 0)),
		OrgInviteTemplateID:        int(getEnvInt64("LISTMONK_ORG_INVITE_TEMPLATE_ID", 0)),
		RetentionWarningTemplateID: int(getEnvInt64("LISTMONK_RETENTION_WARNING_TEMPLATE_ID", 0)),
		Allowlist:                  email.ParseAllowlist(os.Getenv("EMAIL_ALLOWLIST")),
		DeveloperEmail:             os.Getenv("DEVELOPER_EMAIL"),
		FromAddress:                getEnv("EMAIL_FROM_ADDRESS", "noreply@sendrec.eu"),
		FromName:                   os.Getenv("EMAIL_FROM_NAME"),
		TemplateDir:                os.Getenv("EMAIL_TEMPLATE_DIR"),

		SMTPHost:        os.Getenv("SMTP_HOST"),
		SMTPPort:        int(getEnvInt64("SMTP_PORT", 587)),
		SMTPUsername:    os.Getenv("SMTP_USERNAME"),
		SMTPPassword:    os.Getenv("SMTP_PASSWORD"),
		SMTPTLS:         getEnv("SMTP_TLS", "starttls"),
		SendmailEnabled: getEnv("EMAIL_USE_SENDMAIL", "false") == "true",
	})

	aiEnabled := getEnv("AI_ENABLED", "false") == "true"

	slackClient := slackpkg.New(db.Pool)
	var webhookClient *webhookpkg.Client
	if legacyWebhooks {
		webhookClient = webhookpkg.New(db.Pool)
	}

	// The operator's branding for every viewer page on this install, under any
	// personal, workspace or per-video branding. Refuse to start on a bad value
	// rather than render it.
	if err := video.SetInstanceBranding(video.InstanceBranding{
		Name:            os.Getenv("BRANDING_DEFAULT_NAME"),
		LogoURL:         os.Getenv("BRANDING_DEFAULT_LOGO_URL"),
		ColorBackground: os.Getenv("BRANDING_DEFAULT_COLOR_BACKGROUND"),
		ColorSurface:    os.Getenv("BRANDING_DEFAULT_COLOR_SURFACE"),
		ColorText:       os.Getenv("BRANDING_DEFAULT_COLOR_TEXT"),
		ColorAccent:     os.Getenv("BRANDING_DEFAULT_COLOR_ACCENT"),
		FooterText:      os.Getenv("BRANDING_DEFAULT_FOOTER_TEXT"),
	}); err != nil {
		log.Fatalf("invalid BRANDING_DEFAULT_* configuration: %v", err)
	}

	creemAPIKey := os.Getenv("CREEM_API_KEY")
	// Billing is on exactly when the server builds its billing handlers.
	billingEnabled := creemAPIKey != ""
	creemWebhookSecret := os.Getenv("CREEM_WEBHOOK_SECRET")
	// Billing enabled without a webhook secret leaves /api/webhooks/creem
	// forgeable, so refuse to start rather than serve entitlements to anyone.
	if creemAPIKey != "" && creemWebhookSecret == "" {
		log.Fatal("CREEM_WEBHOOK_SECRET is required when CREEM_API_KEY is set")
	}
	creemProProductID := os.Getenv("CREEM_PRO_PRODUCT_ID")
	creemOrgProProductID := os.Getenv("CREEM_ORG_PRO_PRODUCT_ID")
	creemBusinessProductID := os.Getenv("CREEM_BUSINESS_PRODUCT_ID")
	creemOrgBusinessProductID := os.Getenv("CREEM_ORG_BUSINESS_PRODUCT_ID")

	slog.Info("sendrec starting", "version", version)

	registrationEnabled := getEnv("REGISTRATION_ENABLED", "true") == "true"
	planBadgeEnabled := getEnv("PLAN_BADGE_ENABLED", "false") == "true"

	cleanupCtx, cleanupCancel := context.WithCancel(context.Background())
	defer cleanupCancel()
	monitor := &readiness.Monitor{Pool: db.Pool, Output: os.Stdout}
	go monitor.Run(cleanupCtx)
	eventWorker, err := mpdevents.NewWorker(db.Pool, mpdevents.Config{Enabled: strictBool("MPD_EVENTS_ENABLED", false), Destination: os.Getenv("MPD_EVENT_RECEIVER_URL"), KeyID: os.Getenv("MPD_EVENT_KEY_ID"), SigningKey: []byte(os.Getenv("MPD_EVENT_SIGNING_KEY"))})
	if err != nil {
		log.Fatal("invalid managed event configuration")
	}
	go eventWorker.Run(cleanupCtx)
	serviceConfig := video.MPDServiceConfig{
		Enabled:                      strictBool("MPD_SERVICE_ENABLED", false),
		WorkspaceID:                  os.Getenv("MPD_WORKSPACE_ID"),
		TenantID:                     os.Getenv("MPD_TENANT_ID"),
		TokenHashes:                  splitConfigured("MPD_SERVICE_TOKEN_HASHES"),
		LegacyPublicationTokenHashes: splitConfigured("MPD_LEGACY_PUBLICATION_TOKEN_HASHES"),
		ProcessingProgress:           strictBool("MPD_PROCESSING_PROGRESS_ENABLED", false),
		WatchShare:                   strictBool("MPD_WATCH_SHARE_ENABLED", false),
	}
	serviceConfig.ResultAuthority, err = video.NewResultAuthority(serviceConfig, os.Getenv("MPD_RESULT_AUTHORITY_ORIGIN"), os.Getenv("MPD_RESULT_AUTHORITY_TOKEN"))
	if err != nil {
		log.Fatal("invalid result authority configuration")
	}
	// The staff preview dates recordings in the clinic's zone, as Staff OS lists them.
	clinicZone, err := time.LoadLocation(getEnv("MPD_CLINIC_TIMEZONE", video.DefaultClinicZone))
	if err != nil {
		log.Fatalf("invalid MPD_CLINIC_TIMEZONE: %v", err)
	}
	serviceConfig.ClinicZone = clinicZone
	video.SetMPDPatientPages(serviceConfig.Enabled)
	video.SetBrandFontDir(os.Getenv("BRAND_FONT_DIR"))
	importConfig := video.MPDImportConfig{TokenHashes: splitConfigured("MPD_IMPORT_TOKEN_HASHES"), OwnerUserID: os.Getenv("MPD_IMPORT_OWNER_USER_ID"), WorkspaceID: os.Getenv("MPD_WORKSPACE_ID")}
	if (len(importConfig.TokenHashes) == 0) != (importConfig.OwnerUserID == "") ||
		(importConfig.OwnerUserID != "" && importConfig.WorkspaceID == "") {
		log.Fatal("MPD_IMPORT_TOKEN_HASHES and MPD_IMPORT_OWNER_USER_ID must be set together, with MPD_WORKSPACE_ID")
	}
	if serviceConfig.Enabled && (serviceConfig.WorkspaceID == "" || serviceConfig.TenantID == "" || len(serviceConfig.TokenHashes) == 0) {
		log.Fatal("managed service configuration incomplete")
	}
	identityConfig := mpd.Config{Enabled: strictBool("MPD_IDENTITY_ENABLED", false), Issuer: os.Getenv("MPD_COGNITO_ISSUER"), ClientID: os.Getenv("MPD_COGNITO_CLIENT_ID"), ClientSecret: os.Getenv("MPD_COGNITO_CLIENT_SECRET"), AccessURL: os.Getenv("MPD_ACCESS_URL"), BaseURL: baseURL, JWTSecret: jwtSecret, EncryptionSecret: os.Getenv("MPD_SESSION_ENCRYPTION_KEY"), AllowedClientIDs: splitConfigured("MPD_ALLOWED_CLIENT_IDS"), AllowedOrigins: splitConfigured("MPD_ALLOWED_ORIGINS")}
	if identityConfig.Enabled && (serviceConfig.WorkspaceID == "" || serviceConfig.TenantID == "") {
		log.Fatal("managed identity requires workspace and tenant bindings")
	}
	srv := server.New(server.Config{
		MPD: identityConfig, MPDService: serviceConfig, MPDImport: importConfig,
		Readiness:                 readiness.Checker{Database: db.Ping, Storage: store.Check, Workers: monitor.WorkersProbe},
		DB:                        db.Pool,
		Pinger:                    db,
		Storage:                   store,
		WebFS:                     webFS,
		JWTSecret:                 jwtSecret,
		BaseURL:                   baseURL,
		Version:                   version,
		RegistrationEnabled:       registrationEnabled,
		PlanBadgeEnabled:          planBadgeEnabled,
		MaxUploadBytes:            getEnvInt64("MAX_UPLOAD_BYTES", 500*1024*1024),
		MaxVideosPerMonth:         freeLimit("MAX_VIDEOS_PER_MONTH", plans.Free.MaxVideosPerMonth, billingEnabled),
		MaxVideoDurationSeconds:   freeLimit("MAX_VIDEO_DURATION_SECONDS", plans.Free.MaxVideoDurationSeconds, billingEnabled),
		MaxPlaylists:              freeLimit("MAX_PLAYLISTS", plans.Free.MaxPlaylists, billingEnabled),
		MaxWorkspaces:             freeLimit("MAX_WORKSPACES", plans.Free.MaxOrgsOwned, billingEnabled),
		BrandingLogoURL:           os.Getenv("BRANDING_DEFAULT_LOGO_URL"),
		BrandingName:              os.Getenv("BRANDING_DEFAULT_NAME"),
		BrandingColorAccent:       os.Getenv("BRANDING_DEFAULT_COLOR_ACCENT"),
		S3PublicEndpoint:          os.Getenv("S3_PUBLIC_ENDPOINT"),
		EnableDocs:                getEnv("API_DOCS_ENABLED", "false") == "true",
		BrandingEnabled:           getEnv("BRANDING_ENABLED", "false") == "true",
		AiEnabled:                 aiEnabled,
		TranscriptionEnabled:      getEnv("TRANSCRIPTION_ENABLED", "false") == "true",
		NoiseReductionFilter:      os.Getenv("NOISE_REDUCTION_FILTER"),
		AllowedFrameAncestors:     os.Getenv("ALLOWED_FRAME_ANCESTORS"),
		AnalyticsScript:           strings.ReplaceAll(os.Getenv("ANALYTICS_SCRIPT"), `\"`, `"`),
		EmailSender:               emailClient,
		CommentNotifier:           emailClient,
		ViewNotifier:              emailClient,
		SlackNotifier:             slackClient,
		WebhookClient:             webhookClient,
		CreemAPIKey:               creemAPIKey,
		CreemWebhookSecret:        creemWebhookSecret,
		CreemProProductID:         creemProProductID,
		CreemOrgProProductID:      creemOrgProProductID,
		CreemBusinessProductID:    creemBusinessProductID,
		CreemOrgBusinessProductID: creemOrgBusinessProductID,
		GoogleClientID:            getEnv("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret:        getEnv("GOOGLE_CLIENT_SECRET", ""),
		GoogleAllowedDomains:      email.ParseAllowlist(getEnv("GOOGLE_AUTH_ALLOWED_DOMAINS", "")),
		MicrosoftClientID:         getEnv("MICROSOFT_CLIENT_ID", ""),
		MicrosoftClientSecret:     getEnv("MICROSOFT_CLIENT_SECRET", ""),
		GitHubSSOClientID:         getEnv("GITHUB_SSO_CLIENT_ID", ""),
		GitHubSSOClientSecret:     getEnv("GITHUB_SSO_CLIENT_SECRET", ""),
	})

	if creemAPIKey != "" {
		slog.Info("Creem billing enabled")
	}

	var aiClient *video.AIClient
	if aiEnabled {
		aiTimeout := 60 * time.Second
		if v := os.Getenv("AI_TIMEOUT"); v != "" {
			if d, err := time.ParseDuration(v); err == nil {
				aiTimeout = d
			}
		}
		aiClient = video.NewAIClient(
			os.Getenv("AI_BASE_URL"),
			os.Getenv("AI_API_KEY"),
			getEnv("AI_MODEL", "mistral-small-latest"),
			aiTimeout,
		)
		slog.Info("AI summaries enabled", "model", getEnv("AI_MODEL", "mistral-small-latest"), "timeout", aiTimeout.String())
	}

	// Bounds how many ffmpeg encodes run at once. Each 1080p encode peaks around
	// 300 MB inside this process, so concurrency multiplies peak memory directly;
	// raise it together with the pod's memory, not on its own. Set before any
	// worker starts: it replaces a package-level value those goroutines read.
	video.SetEncoderConcurrency(int(getEnvInt64("MAX_CONCURRENT_ENCODES", video.DefaultEncoderConcurrency)))

	video.StartCleanupLoop(cleanupCtx, db.Pool, store, 10*time.Minute)

	if getEnv("TRANSCRIPTION_ENABLED", "false") == "true" {
		transcriber, err := video.NewTranscriberFromEnv(store)
		if err != nil {
			slog.Error("transcriber configuration invalid", "error", err)
			os.Exit(1)
		}
		// Transcriptions run at once in this process. Local Whisper runs one.
		concurrency := int(getEnvInt64("MAX_CONCURRENT_TRANSCRIPTIONS", video.DefaultTranscriptionConcurrency))
		video.StartTranscriptionWorker(video.TranscriptionContext(cleanupCtx), db.Pool, store, transcriber, 5*time.Second, concurrency, aiEnabled)
	}
	video.StartSummaryWorker(cleanupCtx, db.Pool, aiClient, 10*time.Second)
	video.StartDocumentWorker(cleanupCtx, db.Pool, aiClient, 10*time.Second)
	if optionalWorkers {
		video.StartDigestWorker(cleanupCtx, db.Pool, emailClient, baseURL)
	}
	video.StartTranscodeWorker(cleanupCtx, db.Pool, store, 2*time.Minute)
	// Reclaims videos whose editing job died with the process. Runs more often
	// than the 15 minute staleness bound so a stranded row is picked up soon
	// after it becomes eligible.
	video.StartStuckProcessingWorker(cleanupCtx, db.Pool, store, webhookClient, baseURL, 5*time.Minute)
	if optionalWorkers {
		video.StartOnboardingWorker(cleanupCtx, db.Pool, emailClient, baseURL)
		video.StartRetentionWorker(cleanupCtx, db.Pool, emailClient, baseURL)
	}

	httpServer := &http.Server{
		Addr:              fmt.Sprintf(":%s", port),
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	shutdownCh := make(chan os.Signal, 1)
	signal.Notify(shutdownCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		slog.Info("sendrec listening", "port", port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-shutdownCh
	slog.Info("shutting down")

	// First, while the database is surely reachable: the task definition's
	// stopTimeout gives shutdown 60 seconds before ECS kills the task.
	requeueCtx, requeueCancel := context.WithTimeout(context.Background(), 5*time.Second)
	video.RequeueInFlightTranscription(requeueCtx, db.Pool)
	requeueCancel()
	releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	video.ReleaseInFlightEncodes(releaseCtx, db.Pool)
	releaseCancel()
	// Then stop the running transcripts so their provider's cleanup deletes
	// the staged audio and jobs before the task goes. At most 5 + 5 + 12 s, then
	// the 10 s HTTP drain, inside the 60 s stop timeout.
	video.StopTranscription(12 * time.Second)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Fatalf("shutdown failed: %v", err)
	}
	slog.Info("shutdown complete")
}

func getEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// freeLimit reads a free-plan limit. Without billing, as on a self-hosted
// install, nothing could ever lift a limit, so the default is 0 (unlimited);
// with billing it is the free plan's own. An explicit value always wins.
func freeLimit(key string, planValue int, billingEnabled bool) int {
	fallback := 0
	if billingEnabled {
		fallback = planValue
	}
	return int(getEnvInt64(key, int64(fallback)))
}

func getEnvInt64(key string, fallback int64) int64 {
	if value := os.Getenv(key); value != "" {
		if parsed, err := strconv.ParseInt(value, 10, 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func strictBool(name string, fallback bool) bool {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	if raw != "true" && raw != "false" {
		log.Fatalf("invalid boolean configuration for %s", name)
	}
	return raw == "true"
}
func splitConfigured(name string) []string {
	var values []string
	for _, raw := range strings.Split(os.Getenv(name), ",") {
		if value := strings.TrimSpace(raw); value != "" {
			values = append(values, value)
		}
	}
	return values
}
