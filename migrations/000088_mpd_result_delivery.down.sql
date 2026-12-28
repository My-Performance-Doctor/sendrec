-- Downgrading an admitted deployment would restore the old public reader.
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM mpd_video_state WHERE result_policy IS NOT NULL) THEN
  RAISE EXCEPTION 'admitted recordings require the result gate';
 END IF;
END $$;
DROP TRIGGER mpd_result_asset_trigger ON videos;
DROP FUNCTION mpd_result_asset_gate();
DROP TRIGGER mpd_result_gate_trigger ON mpd_video_state;
DROP FUNCTION mpd_result_gate();
DROP INDEX mpd_pilot_recording;
DROP TABLE mpd_result_tokens;
ALTER TABLE mpd_video_state DROP CONSTRAINT mpd_result_admission, DROP COLUMN result_revision, DROP COLUMN result_policy;
