-- Stable playback URLs (add-mpd-stable-playback-url). Only the token's SHA-256
-- digest is stored; the token itself is shown once, to the service caller.
CREATE TABLE mpd_playback_tokens (
 token_hash TEXT PRIMARY KEY,
 video_id UUID NOT NULL,
 media_version INTEGER NOT NULL,
 tenant_id UUID NOT NULL,
 workspace_id UUID NOT NULL,
 issued_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 expires_at TIMESTAMPTZ NOT NULL,
 CHECK (expires_at > issued_at)
);
CREATE INDEX mpd_playback_tokens_expires ON mpd_playback_tokens(expires_at);
