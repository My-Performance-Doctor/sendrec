UPDATE mpd_video_state SET published=false,published_at=NULL WHERE access_mode='legacy_link_only';
DROP TRIGGER mpd_legacy_link_video_change_trigger ON videos;
DROP FUNCTION mpd_legacy_link_video_change();
DROP TRIGGER mpd_retire_legacy_link_trigger ON mpd_video_state;
DROP FUNCTION mpd_retire_legacy_link();
DROP FUNCTION mpd_new_legacy_share_token();
DROP VIEW mpd_current_legacy_links;
DROP VIEW mpd_hidden_vimeo_imports;
ALTER TABLE mpd_vimeo_imports DROP COLUMN imported_media_version;
ALTER TABLE mpd_video_state
 DROP CONSTRAINT mpd_access_binding,
 DROP COLUMN access_mode,
 DROP COLUMN legacy_link_version,
 DROP COLUMN legacy_link_tenant,
 DROP COLUMN legacy_link_owner,
 DROP COLUMN legacy_link_vimeo_id;
