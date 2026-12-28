package video

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

func (h *Handler) loadPlaylistVideos(ctx context.Context, playlistID string) ([]playlistWatchVideoItem, error) {
	rows, err := h.db.Query(ctx,
		`SELECT v.id, v.title, v.duration, v.share_token, v.content_type, v.file_key,
		        v.thumbnail_key, s.video_id IS NOT NULL
		 FROM playlist_videos pv
		 JOIN videos v ON v.id = pv.video_id AND v.status IN ('ready', 'processing')
		 LEFT JOIN mpd_video_state s ON s.video_id=v.id
         WHERE pv.playlist_id = $1 AND (s.video_id IS NULL OR
            (s.result_policy IS DISTINCT FROM 'exclusive' AND s.published AND s.deleted_at IS NULL
            AND v.share_password IS NOT NULL AND (v.share_expires_at IS NULL OR v.share_expires_at>now())))
		   AND NOT EXISTS (SELECT 1 FROM mpd_hidden_vimeo_imports i WHERE i.video_id=v.id)
		 ORDER BY pv.position, v.created_at`,
		playlistID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]playlistWatchVideoItem, 0)
	for rows.Next() {
		var id, videoTitle, videoShareToken, contentType, fileKey string
		var duration int
		var thumbnailKey *string
		var managed bool

		if err := rows.Scan(&id, &videoTitle, &duration, &videoShareToken, &contentType, &fileKey, &thumbnailKey, &managed); err != nil {
			return nil, err
		}

		// A newly inserted managed item has not passed this playlist request's individual gate.
		if managed && !managedShare(ctx, videoShareToken) {
			return nil, errors.New("playlist access changed")
		}
		videoURL, err := h.storage.GenerateDownloadURL(knownMPDObject(ctx, fileKey, managed), fileKey, 1*time.Hour)
		if err != nil {
			slog.Error("playlist: failed to generate video URL", "video_id", id, "error", err)
			continue
		}

		item := playlistWatchVideoItem{
			Managed:     managed,
			ID:          id,
			Title:       videoTitle,
			Duration:    duration,
			ShareToken:  videoShareToken,
			VideoURL:    videoURL,
			ContentType: contentType,
		}

		if thumbnailKey != nil {
			thumbURL, err := h.storage.GenerateDownloadURL(knownMPDObject(ctx, *thumbnailKey, managed), *thumbnailKey, 1*time.Hour)
			if err == nil {
				item.ThumbnailURL = thumbURL
			}
		}

		items = append(items, item)
	}

	return items, nil
}
