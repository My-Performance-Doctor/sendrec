-- Operator admission is per recording. No implicit conversion of existing shares.
-- A revision is created on admission and replaced when a binding could change.
ALTER TABLE mpd_video_state
 ADD COLUMN result_policy text CHECK (result_policy IN ('exclusive','independent')),
 ADD COLUMN result_revision uuid,
 ADD CONSTRAINT mpd_result_admission CHECK ((result_policy IS NULL) = (result_revision IS NULL));

CREATE TABLE mpd_result_tokens (
 token_hash text PRIMARY KEY,
 video_id uuid NOT NULL REFERENCES mpd_video_state(video_id),
 media_version integer NOT NULL CHECK (media_version>0),
 revision uuid NOT NULL,
 tenant_id uuid NOT NULL,
 workspace_id uuid NOT NULL,
 grant_id uuid NOT NULL,
 approval_id uuid NOT NULL,
 asset_id text NOT NULL CHECK (asset_id ~ '^[0-9a-f]{64}$'),
 kind text NOT NULL CHECK (kind IN ('video','poster','captions')),
 issued_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL,
 CHECK (expires_at>issued_at AND expires_at<=issued_at + interval '1 hour')
);
CREATE INDEX mpd_result_expires ON mpd_result_tokens(expires_at);
CREATE INDEX mpd_result_recording ON mpd_result_tokens(video_id);
CREATE INDEX mpd_pilot_recording ON mpd_playback_tokens(video_id);

-- An application rollback cannot restore a recording-wide playback credential.
CREATE FUNCTION mpd_result_gate() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.result_policy IS NOT NULL AND
    (NEW.result_policy IS NULL OR
     (OLD.result_policy='exclusive' AND NEW.result_policy<>'exclusive')) THEN
  RAISE EXCEPTION 'cannot reopen retired recording credentials';
 END IF;
 IF ROW(OLD.published,OLD.deleted_at,OLD.media_version,OLD.access_mode,OLD.tenant_id,OLD.result_policy,OLD.result_revision)
    IS DISTINCT FROM
    ROW(NEW.published,NEW.deleted_at,NEW.media_version,NEW.access_mode,NEW.tenant_id,NEW.result_policy,NEW.result_revision) THEN
  IF NEW.result_policy IS NOT NULL THEN
   NEW.result_revision := gen_random_uuid();
   DELETE FROM mpd_result_tokens WHERE video_id=OLD.video_id;
  END IF;
  DELETE FROM mpd_playback_tokens WHERE video_id=OLD.video_id;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER mpd_result_gate_trigger BEFORE UPDATE ON mpd_video_state
 FOR EACH ROW EXECUTE FUNCTION mpd_result_gate();

-- Cover same-version replacement, password, expiry, failed edit and derivative changes.
CREATE FUNCTION mpd_result_asset_gate() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF ROW(OLD.status,OLD.file_key,OLD.thumbnail_key,OLD.transcript_key,OLD.ios_normalized,
        OLD.content_type,OLD.share_password,OLD.share_expires_at,OLD.email_gate_enabled,OLD.share_token)
    IS DISTINCT FROM
    ROW(NEW.status,NEW.file_key,NEW.thumbnail_key,NEW.transcript_key,NEW.ios_normalized,
        NEW.content_type,NEW.share_password,NEW.share_expires_at,NEW.email_gate_enabled,NEW.share_token) THEN
  UPDATE mpd_video_state SET result_revision=gen_random_uuid()
   WHERE video_id=NEW.id AND result_policy IS NOT NULL;
  IF ROW(OLD.status,OLD.file_key,OLD.ios_normalized,OLD.content_type,OLD.share_password,OLD.share_expires_at,OLD.email_gate_enabled)
     IS DISTINCT FROM
     ROW(NEW.status,NEW.file_key,NEW.ios_normalized,NEW.content_type,NEW.share_password,NEW.share_expires_at,NEW.email_gate_enabled)
     AND EXISTS (SELECT 1 FROM mpd_video_state WHERE video_id=NEW.id) THEN
   DELETE FROM mpd_playback_tokens WHERE video_id=NEW.id;
  END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER mpd_result_asset_trigger AFTER UPDATE OF status,file_key,thumbnail_key,transcript_key,ios_normalized,
 content_type,share_password,share_expires_at,email_gate_enabled,share_token ON videos
 FOR EACH ROW EXECUTE FUNCTION mpd_result_asset_gate();
