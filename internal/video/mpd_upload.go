package video

import (
	"context"
	"errors"
	"time"

	"github.com/sendrec/sendrec/internal/database"
	"github.com/sendrec/sendrec/internal/mpd"
	objectstore "github.com/sendrec/sendrec/internal/storage"
)

type immutableUploadStorage interface {
	GenerateImmutableUploadURL(context.Context, string, string, int64, time.Duration) (string, error)
}

func (h *Handler) recordingUploadURL(ctx context.Context, key, content string, size int64) (string, map[string]string, error) {
	if _, managed := mpd.PrincipalFromContext(ctx); !managed {
		signed, err := h.storage.GenerateUploadURL(ctx, key, content, size, 30*time.Minute)
		return signed, nil, err
	}
	return h.managedUploadURL(ctx, key, content, size, 30*time.Minute)
}

// managedUploadURL returns all required headers, including on renewal.
func (h *Handler) managedUploadURL(ctx context.Context, key, content string, size int64, expiry time.Duration) (string, map[string]string, error) {
	immutable, ok := h.storage.(immutableUploadStorage)
	if !ok {
		return "", nil, errors.New("managed recordings require write-once upload storage")
	}
	signed, err := immutable.GenerateImmutableUploadURL(ctx, key, content, size, expiry)
	if err != nil {
		return "", nil, err
	}
	return signed, map[string]string{"If-None-Match": "*", "Cache-Control": objectstore.PrivateCache}, nil
}

func (s boundedMPDStorage) GenerateImmutableUploadURL(ctx context.Context, key, content string, size int64, expiry time.Duration) (string, error) {
	immutable, ok := s.ObjectStorage.(immutableUploadStorage)
	if !ok {
		return "", errors.New("managed recordings require write-once upload storage")
	}
	return immutable.GenerateImmutableUploadURL(ctx, key, content, size, expiry)
}

// A lost finalize response may be retried without rescheduling work. Only the
// same authenticated owner/workspace and an existing finalized row qualify.
func (h *Handler) managedFinalizeCompleted(ctx context.Context, videoID, userID string) (bool, error) {
	principal, managed := mpd.PrincipalFromContext(ctx)
	if !managed || principal.UserID != userID {
		return false, nil
	}
	var completed bool
	err := h.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM videos v JOIN mpd_video_state s ON s.video_id=v.id WHERE v.id=$1 AND v.user_id=$2 AND v.organization_id=$3 AND v.status IN ('ready','processing') AND s.deleted_at IS NULL)`, videoID, userID, principal.OrganizationID).Scan(&completed)
	return completed, err
}

// uploadDerivative checks the parent recording. New object keys are not in videos until publication.
func uploadDerivative(ctx context.Context, db database.DBTX, store ObjectStorage, videoID, key, path, content string) error {
	var managed bool
	if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mpd_video_state WHERE video_id=$1)`, videoID).Scan(&managed); err != nil {
		return errors.New("recording policy unavailable")
	}
	if managed {
		ctx = objectstore.WithPrivateCache(ctx)
	}
	return store.UploadFile(ctx, key, path, content)
}
