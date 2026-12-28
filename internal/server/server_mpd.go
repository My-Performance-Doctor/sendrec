package server

import (
	"github.com/go-chi/chi/v5"
	"github.com/sendrec/sendrec/internal/mpd"
	"github.com/sendrec/sendrec/internal/ratelimit"
	"github.com/sendrec/sendrec/internal/video"
	"net/http"
)

// The playback route's own limit, a starting point the service's owner may
// change. Its caller sits behind one address for every viewer and asks once when
// a video opens and once more every few minutes for each viewer still playing.
var mpdPlaybackRate, mpdPlaybackBurst = 10.0, 40

const mpdPostersPath = "/api/integrations/mpd/videos/posters"

// The stable playback URL's limits. It sees every range request a player makes.
// The bucket per token keeps one viewer scrubbing from starving the others; its
// size is provisional until the app team has measured an aggressive scrub. The
// bucket per client address counts misses: malformed, unknown or expired
// tokens, gate refusals and failed lookups, to bound guessing and a flood during
// a database fault. Each refill is a variable so tests can make it negligible.
var (
	mpdStableTokenRate, mpdStableTokenBurst = 5.0, 40
	mpdStableMissRate, mpdStableMissBurst   = 10.0, 40
)

func (s *Server) registerMPDMediaRoutes(cfg Config) {
	if cfg.Readiness != nil {
		s.router.Handle("/api/ready", cfg.Readiness)
	}
	// MPD's heading font, where its runtime image carries it.
	s.router.Get("/fonts/brand/tt-neoris-demibold.ttf", video.BrandFont)
	s.router.Head("/fonts/brand/tt-neoris-demibold.ttf", video.BrandFont)
	if s.videoHandler == nil {
		return
	}
	s.videoHandler.BoundMPDMediaURLs()
	adapter := s.videoHandler.MPDAdapter(cfg.MPDService)
	playbackLimiter := ratelimit.NewLimiter(mpdPlaybackRate, mpdPlaybackBurst)
	s.router.Route("/api/integrations/mpd/videos/{videoId}", func(r chi.Router) {
		r.Use(adapter.Authenticate)
		r.Get("/", adapter.Metadata)
		r.Get("/transcript", adapter.Transcript)
		r.Put("/password", adapter.Password)
		r.Put("/publication", adapter.Publication)
		r.Put("/patient-summary", adapter.PatientSummary)
		r.Post("/retry", adapter.Retry)
		// Media signing shares a bucket after authentication.
		r.With(playbackLimiter.Middleware).Post("/playback", adapter.PlaybackMedia)
		r.With(playbackLimiter.Middleware).Get("/result-assets", adapter.ResultAssets)
		r.With(playbackLimiter.Middleware).Post("/result-playback", adapter.IssueResultPlayback)
	})
	s.router.With(adapter.Authenticate, playbackLimiter.Middleware).
		Post(mpdPostersPath, adapter.Posters)
	// The stable playback URL the playback route hands out. Its token is its only
	// credential; the handler checks the service switch, its limits and every gate.
	stable := adapter.StablePlayback(ratelimit.NewLimiter(mpdStableTokenRate, mpdStableTokenBurst),
		ratelimit.NewLimiter(mpdStableMissRate, mpdStableMissBurst))
	s.router.Method(http.MethodGet, "/api/mpd/playback/{playbackToken}", stable)
	s.router.Method(http.MethodHead, "/api/mpd/playback/{playbackToken}", stable)
	result := adapter.ResultPlayback(ratelimit.NewLimiter(mpdStableTokenRate, mpdStableTokenBurst), ratelimit.NewLimiter(mpdStableMissRate, mpdStableMissBurst))
	s.router.Method(http.MethodGet, "/api/mpd/playback/result/{playbackToken}", result)
	s.router.Method(http.MethodHead, "/api/mpd/playback/result/{playbackToken}", result)
	// SNDR-1's operator import, off unless its own tokens and owner are configured.
	if cfg.MPDImport.Enabled() {
		importer := s.videoHandler.MPDImporter(cfg.MPDImport)
		s.router.With(s.videoLimiter.Middleware, importer.Authenticate, maxBodySize(2048)).Post("/api/integrations/mpd/imports", importer.Import)
	}
	media := s.videoHandler.MPDMedia(s.mpdHandler, cfg.MPDService, cfg.MPD.AllowedOrigins)
	// The same bucket as the other /api/videos routes: preview handoffs and upload
	// links each write a row or sign a URL.
	s.router.Group(func(r chi.Router) {
		r.Use(s.videoLimiter.Middleware)
		r.Use(s.authHandler.Middleware)
		r.Use(maxBodySize(64 * 1024))
		r.Get("/api/videos/{id}/mpd", media.Info)
		r.Post("/api/videos/{id}/preview", media.CreatePreview)
		r.Put("/api/videos/{id}/publication", media.Publish)
		r.Post("/api/videos/{id}/upload-url", s.videoHandler.RenewUpload)
	})
	s.router.Group(func(r chi.Router) {
		r.Use(s.watchLimiter.Middleware, maxBodySize(2048))
		r.Post("/api/mpd/preview/redeem", media.RedeemPreview)
		r.Post("/api/mpd/preview/media", media.PreviewMedia)
		r.Post("/api/mpd/preview/session", media.PreviewPlayback)
		r.Post("/api/mpd/preview/playback-start", media.PreviewPlayback)
	})
	s.router.Get("/mpd-preview", s.videoHandler.MPDPreviewPage)
	s.router.Get("/api/mpd/player.js", s.videoHandler.MPDPlayerScript)
	s.router.Group(func(r chi.Router) {
		r.Use(s.watchLimiter.Middleware, maxBodySize(2048), s.videoHandler.MPDPublicAccess)
		r.Get("/api/watch/{shareToken}/renew", s.videoHandler.RenewWatchMedia)
		r.With(s.videoHandler.MPDPlaybackAccess).Post("/api/watch/{shareToken}/playback-session", func(w http.ResponseWriter, r *http.Request) {
			var principal *mpd.Principal
			if c, err := r.Cookie("mpd_classification"); err == nil && s.mpdHandler != nil {
				validated, err := s.mpdHandler.ValidateClassification(r.Context(), c.Value)
				if err == nil {
					principal = validated
				}
			}
			s.videoHandler.MPDPlaybackSession(w, r, principal)
		})
		r.With(s.videoHandler.MPDPlaybackAccess).Post("/api/watch/{shareToken}/playback-start", s.videoHandler.MPDPlaybackStart)
		r.With(s.videoHandler.MPDPlaybackAccess).Post("/api/watch/{shareToken}/playback-progress", s.videoHandler.MPDPlaybackProgress)
	})
}
