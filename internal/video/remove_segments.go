package video

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/sendrec/sendrec/internal/database"
	"github.com/sendrec/sendrec/internal/httputil"
)

type removeSegmentsRequest struct {
	Segments []segmentRange `json:"segments"`
}

type segmentRange struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

const maxSegments = 200

func (h *Handler) RemoveSegments(w http.ResponseWriter, r *http.Request) {
	videoID := chi.URLParam(r, "id")

	var req removeSegmentsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if len(req.Segments) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "segments must not be empty")
		return
	}
	if len(req.Segments) > maxSegments {
		httputil.WriteError(w, http.StatusBadRequest, "too many segments (max 200)")
		return
	}

	for _, seg := range req.Segments {
		if seg.Start < 0 {
			httputil.WriteError(w, http.StatusBadRequest, "segment start must not be negative")
			return
		}
		if seg.End <= seg.Start {
			httputil.WriteError(w, http.StatusBadRequest, "segment end must be greater than start")
			return
		}
	}

	for i := 1; i < len(req.Segments); i++ {
		if req.Segments[i].Start < req.Segments[i-1].Start {
			httputil.WriteError(w, http.StatusBadRequest, "segments must be sorted by start time")
			return
		}
		if req.Segments[i].Start < req.Segments[i-1].End {
			httputil.WriteError(w, http.StatusBadRequest, "segments must not overlap")
			return
		}
	}

	where, args := orgRowFilter(r.Context(), videoID, nil, "")
	var duration int
	var fileKey string
	var assetStem string
	var status string
	var contentType string
	var videoOwnerID string
	err := h.db.QueryRow(r.Context(),
		`SELECT duration, file_key, `+recordingAssetStem+`, status, content_type, user_id FROM videos WHERE `+where, args...,
	).Scan(&duration, &fileKey, &assetStem, &status, &contentType, &videoOwnerID)
	if err != nil {
		httputil.WriteError(w, http.StatusNotFound, "video not found")
		return
	}
	if status != "ready" {
		httputil.WriteError(w, http.StatusConflict, "video is currently being processed")
		return
	}

	for _, seg := range req.Segments {
		if seg.End > float64(duration) {
			httputil.WriteError(w, http.StatusBadRequest, "segment end exceeds video duration")
			return
		}
	}

	var removedTime float64
	for _, seg := range req.Segments {
		removedTime += seg.End - seg.Start
	}
	resultDuration := float64(duration) - removedTime
	if resultDuration < 1.0 {
		httputil.WriteError(w, http.StatusBadRequest, "resulting video must be at least 1 second")
		return
	}

	// Claim the version that was read: a conversion may have switched the key
	// since, and the job below would edit the old one.
	updateWhere, updateArgs := orgRowFilter(r.Context(), videoID, []any{fileKey}, "AND status = 'ready' AND file_key = $1")
	var acceptedVersion int
	err = h.db.QueryRow(r.Context(),
		`UPDATE videos SET status = 'processing', processing_started_at = now(), updated_at = now() WHERE `+updateWhere+` RETURNING media_version`, updateArgs...,
	).Scan(&acceptedVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteError(w, http.StatusConflict, "video is already being processed")
		return
	}
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "failed to update video status")
		return
	}

	go func() {
		// The edit re-encodes the take and may wait for the encoder slot behind
		// a normalisation, so it gets the same deadline as the other encodes.
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), editVersionKey{}, acceptedVersion), encodeTimeout(duration))
		defer cancel()
		RemoveSegmentsAsync(ctx, h.db, h.storage, videoID, fileKey, thumbnailFileKey(videoOwnerID, assetStem), contentType, req.Segments, duration)
	}()

	w.WriteHeader(http.StatusAccepted)
}

func buildSegmentFilter(segments []segmentRange) string {
	parts := make([]string, len(segments))
	for i, seg := range segments {
		parts[i] = fmt.Sprintf("between(t,%.3f,%.3f)", seg.Start, seg.End)
	}
	return balancedSum(parts)
}

// balancedSum joins terms with '+' as a balanced tree. ffmpeg's expression
// parser (libavutil/eval.c, MAX_DEPTH) rejects trees deeper than 100 levels,
// and a flat a+b+c chain nests one level per term — so the 200 cuts the API
// allows overflow it on ffmpeg 7+. Balanced, depth grows with log2(n).
func balancedSum(parts []string) string {
	switch len(parts) {
	case 0:
		return "0"
	case 1:
		return parts[0]
	}
	mid := len(parts) / 2
	return "(" + balancedSum(parts[:mid]) + "+" + balancedSum(parts[mid:]) + ")"
}

// audioCodecForContentType pairs the audio codec with the container the output
// is written to. WebM accepts only Vorbis or Opus, so pairing it with AAC makes
// ffmpeg refuse at header write — the filter graph re-times audio, so copying
// the source stream is not an option either.
func audioCodecForContentType(ct string) string {
	switch ct {
	case "video/mp4", "video/quicktime":
		return "aac"
	default:
		return "libopus"
	}
}

// Split audio once at sample-accurate boundaries. aselect drops whole decoded
// packets: a two-millisecond cut can otherwise remove 1024 samples. asegment
// routes successive samples to successive outputs without duplicating input.
func buildSegmentAudioFilter(segments []segmentRange) string {
	timestamps := make([]string, 0, 2*len(segments))
	for _, seg := range segments {
		timestamps = append(timestamps, fmt.Sprintf("%.3f", seg.Start), fmt.Sprintf("%.3f", seg.End))
	}
	outputs := make([]string, 2*len(segments)+1)
	filters := make([]string, len(outputs))
	kept := make([]string, 0, len(segments)+1)
	for i := range outputs {
		outputs[i] = fmt.Sprintf("[aseg%d]", i)
		if i%2 == 0 {
			label := fmt.Sprintf("[akeep%d]", i)
			filters[i] = outputs[i] + "asetpts=PTS-STARTPTS" + label
			kept = append(kept, label)
		} else {
			filters[i] = outputs[i] + "anullsink"
		}
	}
	return "[0:a]asettb=1/sr,asetpts=N,asegment=timestamps='" + strings.Join(timestamps, "|") + "'" + strings.Join(outputs, "") + ";" +
		strings.Join(filters, ";") + ";" + strings.Join(kept, "") + fmt.Sprintf("concat=n=%d:v=0:a=1[a]", len(kept))
}

func buildRemoveSegmentsArgs(inputPath, outputPath, contentType string, segments []segmentRange, audioPresent bool, frame outputFrame) []string {
	betweenExpr := buildSegmentFilter(segments)
	removedTime := make([]string, len(segments))
	for i, seg := range segments {
		removedTime[i] = fmt.Sprintf("gte(T,%.3f)*(%.3f-%.3f)", seg.End, seg.End, seg.Start)
	}
	// Cut before reducing frame rate: cuts aimed at the reduced frame grid could
	// otherwise erase retained source frames. Bound frames before scaling/encoding.
	// Shift by elapsed cut time, not retained frame count: rounding every cut to
	// whole frames accumulates A/V drift when many boundaries fall between frames.
	videoFilter := fmt.Sprintf("[0:v]setpts=PTS-STARTPTS,select='not(%s)',setpts='PTS-%s/TB',fps=60,%s[v]", betweenExpr, balancedSum(removedTime), frame.filter())

	args := append(globalThreads(), inputThreads()...)
	args = append(args, "-i", inputPath)

	if audioPresent {
		filterComplex := videoFilter + ";" + buildSegmentAudioFilter(segments)
		args = append(args, "-filter_complex", filterComplex)
		args = append(args, "-map", "[v]", "-map", "[a]")
		args = append(args, "-c:v", videoCodecForContentType(contentType), "-c:a", audioCodecForContentType(contentType))
	} else {
		args = append(args, "-filter_complex", videoFilter)
		args = append(args, "-map", "[v]")
		args = append(args, "-c:v", videoCodecForContentType(contentType), "-an")
	}

	args = appendEncoderBounds(args, contentType)
	args = append(args, "-y", outputPath)
	return args
}

// See transcodeToMP4 for why this is a var.
var removeSegmentsFromVideo = func(ctx context.Context, inputPath, outputPath, contentType string, segments []segmentRange, audioPresent bool) error {
	args := buildRemoveSegmentsArgs(inputPath, outputPath, contentType, segments, audioPresent, probeOutputFrame(ctx, inputPath))

	// Hold a slot only around ffmpeg itself: the download and upload either
	// side are I/O and would waste the slot.
	release, err := encoders().acquire(ctx)
	if err != nil {
		return err
	}
	defer release()

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg remove segments: %w: %s", err, string(output))
	}
	if _, err := probeVideoProperties(ctx, outputPath); err != nil {
		return fmt.Errorf("invalid edited video: %w", err)
	}
	return nil
}

func RemoveSegmentsAsync(ctx context.Context, db database.DBTX, storage ObjectStorage, videoID, fileKey, thumbnailKey, contentType string, segments []segmentRange, originalDuration int) {
	slog.Info("remove-segments: starting", "video_id", videoID, "segments", len(segments))

	setReadyFallback := func() {
		recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := db.Exec(recoveryCtx,
			`UPDATE videos SET status = 'ready', processing_started_at = NULL, processing_error = $2, updated_at = now() WHERE id = $1 AND file_key = $3 AND status = 'processing'`+editVersionFence(ctx),
			videoID, editFailedMessage, fileKey,
		); err != nil {
			slog.Error("remove-segments: failed to set fallback ready status", "video_id", videoID, "error", err)
		}
	}

	ext := extensionForContentType(contentType)
	tmpInput, err := os.CreateTemp("", "sendrec-remseg-input-*"+ext)
	if err != nil {
		slog.Error("remove-segments: failed to create temp input file", "error", err)
		setReadyFallback()
		return
	}
	tmpInputPath := tmpInput.Name()
	_ = tmpInput.Close()
	defer func() { _ = os.Remove(tmpInputPath) }()

	if err := storage.DownloadToFile(ctx, fileKey, tmpInputPath); err != nil {
		slog.Error("remove-segments: failed to download video", "video_id", videoID, "error", err)
		setReadyFallback()
		return
	}

	audioPresent := hasAudioStream(ctx, tmpInputPath)

	tmpOutput, err := os.CreateTemp("", "sendrec-remseg-output-*"+ext)
	if err != nil {
		slog.Error("remove-segments: failed to create temp output file", "error", err)
		setReadyFallback()
		return
	}
	tmpOutputPath := tmpOutput.Name()
	_ = tmpOutput.Close()
	defer func() { _ = os.Remove(tmpOutputPath) }()

	if err := removeSegmentsFromVideo(ctx, tmpInputPath, tmpOutputPath, contentType, segments, audioPresent); err != nil {
		slog.Error("remove-segments: ffmpeg failed", "video_id", videoID, "error", err)
		setReadyFallback()
		return
	}

	var removedTime float64
	for _, seg := range segments {
		removedTime += seg.End - seg.Start
	}
	newDuration := int(float64(originalDuration) - removedTime)

	if !replaceWithEdit(ctx, db, storage, "remove-segments", videoID, fileKey, thumbnailKey, contentType, tmpOutputPath, newDuration) {
		setReadyFallback()
		return
	}
	slog.Info("remove-segments: completed", "video_id", videoID)
}
