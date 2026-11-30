ALTER TABLE mpd_video_state
 ADD COLUMN access_mode text NOT NULL DEFAULT 'password_required',
 ADD COLUMN legacy_link_version integer,
 ADD COLUMN legacy_link_tenant uuid,
 ADD COLUMN legacy_link_owner uuid,
 ADD COLUMN legacy_link_vimeo_id text,
 ADD CONSTRAINT mpd_access_binding CHECK (
  (access_mode='password_required' AND legacy_link_version IS NULL AND legacy_link_tenant IS NULL
   AND legacy_link_owner IS NULL AND legacy_link_vimeo_id IS NULL)
  OR
  (access_mode='legacy_link_only' AND legacy_link_version IS NOT NULL AND legacy_link_tenant IS NOT NULL
   AND legacy_link_owner IS NOT NULL AND legacy_link_vimeo_id IS NOT NULL)
 );

-- The importer creates managed videos at version 1. Backfill that original
-- version rather than the current version, which may contain edited media.
ALTER TABLE mpd_vimeo_imports
 ADD COLUMN imported_media_version integer NOT NULL DEFAULT 1 CHECK (imported_media_version>0);

-- A passwordless import is accessible only through its own approved link.
CREATE VIEW mpd_hidden_vimeo_imports AS
 SELECT i.video_id FROM mpd_vimeo_imports i JOIN videos v ON v.id=i.video_id WHERE v.share_password IS NULL;

-- A read must match the original admission against the live recording. Public
-- requests carry only the token; the caller cannot supply a scope or a version.
CREATE VIEW mpd_current_legacy_links AS
 SELECT s.video_id
 FROM mpd_video_state s
 JOIN videos v ON v.id=s.video_id
 JOIN mpd_managed_workspaces w ON w.organization_id=v.organization_id AND w.tenant_id=s.tenant_id
 JOIN mpd_vimeo_imports i ON i.video_id=s.video_id AND i.vimeo_video_id=s.legacy_link_vimeo_id
  AND i.imported_media_version=s.legacy_link_version
 WHERE s.access_mode='legacy_link_only' AND s.published AND s.deleted_at IS NULL
   AND s.tenant_id=s.legacy_link_tenant AND s.owner_staff_id=s.legacy_link_owner
   AND s.media_version=s.legacy_link_version AND v.media_version=s.legacy_link_version
   AND v.status='ready' AND v.share_password IS NULL AND NOT v.email_gate_enabled
   AND (v.share_expires_at IS NULL OR v.share_expires_at>now());

CREATE FUNCTION mpd_new_legacy_share_token() RETURNS text LANGUAGE sql VOLATILE AS $$
 SELECT translate(rtrim(encode(uuid_send(gen_random_uuid()),'base64'),'='),'+/','-_')
$$;

-- Clear the grant whenever publication is taken down. Explicit publication
-- writes rotate the video token here. Video lifecycle writes rotate NEW in
-- their own trigger to avoid a nested UPDATE of the row already being written.
CREATE FUNCTION mpd_retire_legacy_link() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.access_mode='legacy_link_only' AND
    (NOT NEW.published OR NEW.deleted_at IS NOT NULL OR NEW.media_version<>OLD.media_version) THEN
  NEW.access_mode := 'password_required';
  NEW.legacy_link_version := NULL;
  NEW.legacy_link_tenant := NULL;
  NEW.legacy_link_owner := NULL;
  NEW.legacy_link_vimeo_id := NULL;
  IF pg_trigger_depth()=1 THEN
   UPDATE videos SET share_token=mpd_new_legacy_share_token() WHERE id=NEW.video_id;
  END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER mpd_retire_legacy_link_trigger BEFORE UPDATE OF published,deleted_at,media_version ON mpd_video_state
 FOR EACH ROW EXECUTE FUNCTION mpd_retire_legacy_link();

-- Run before mpd_video_before_trigger so a failed edit cannot restore the
-- previous link-only publication from the edit snapshot.
CREATE FUNCTION mpd_legacy_link_video_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF (NEW.status<>'ready' OR NEW.media_version<>OLD.media_version OR
     NEW.share_password IS NOT NULL OR NEW.email_gate_enabled OR
     (NEW.share_expires_at IS DISTINCT FROM OLD.share_expires_at AND
      (OLD.share_expires_at<=clock_timestamp() OR NEW.share_expires_at<=clock_timestamp())))
    AND EXISTS (SELECT 1 FROM mpd_video_state WHERE video_id=OLD.id AND access_mode='legacy_link_only') THEN
  NEW.share_token := mpd_new_legacy_share_token();
  UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=OLD.id;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER mpd_legacy_link_video_change_trigger
 BEFORE UPDATE OF status,media_version,share_password,email_gate_enabled,share_expires_at ON videos
 FOR EACH ROW EXECUTE FUNCTION mpd_legacy_link_video_change();
