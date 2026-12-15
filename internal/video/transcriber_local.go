package video

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
)

type localWhisper struct{}

// whisperRun lets one whisper-cli run at a time in this process, so remote
// jobs that all fall back to Whisper during an outage do not split the CPU
// and memory between them. whisperUsers counts runs and runs waiting.
var (
	whisperRun   = make(chan struct{}, 1)
	whisperUsers atomic.Int32
)

// whisperInUse reports whether Whisper is running or has a job waiting.
func whisperInUse() bool { return whisperUsers.Load() > 0 }

// errWhisperBusy is a job whose deadline passed while it waited for another
// Whisper run. The job never ran, so the worker hands it back to the queue.
var errWhisperBusy = errors.New("whisper was busy until the job's deadline")

func newLocalWhisper() *localWhisper { return &localWhisper{} }

func (l *localWhisper) Name() string { return "local-whisper" }

func (l *localWhisper) Available() bool {
	if _, err := exec.LookPath("whisper-cli"); err != nil {
		return false
	}
	if _, err := os.Stat(whisperModelPath()); err != nil {
		return false
	}
	return true
}

func (l *localWhisper) Transcribe(ctx context.Context, audioPath, language string) ([]TranscriptSegment, error) {
	whisperUsers.Add(1)
	defer whisperUsers.Add(-1)
	select {
	case whisperRun <- struct{}{}:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %w", errWhisperBusy, ctx.Err())
		}
		return nil, ctx.Err()
	}
	defer func() { <-whisperRun }()
	// The slot can free as the deadline passes. Whisper has not run, so the
	// job still goes back to the queue.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w: %w", errWhisperBusy, ctx.Err())
	}

	tmpOutput, err := os.CreateTemp("", "sendrec-whisper-out-*")
	if err != nil {
		return nil, fmt.Errorf("create temp output: %w", err)
	}
	outputPrefix := tmpOutput.Name()
	_ = tmpOutput.Close()
	_ = os.Remove(outputPrefix)
	defer func() {
		_ = os.Remove(outputPrefix + ".vtt")
		_ = os.Remove(outputPrefix + ".json")
	}()

	argv := whisperCommand(
		"-m", whisperModelPath(),
		"-f", audioPath,
		"--output-json",
		"-of", outputPrefix,
		"-t", "2",
		"-l", language,
	)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("whisper-cli: %w: %s", err, string(output))
	}

	return parseWhisperJSON(outputPrefix + ".json")
}

// whisperCommand runs whisper-cli at the lowest CPU priority when nice is
// installed, as it is in the Alpine runtime image. Whisper and an encode
// sharing a 2 vCPU task slowed each other badly: a 10 minute recording's
// transcript took 37 minutes instead of 10 and its encode 18 instead of 7.5.
// At nice 19 an encode takes the CPU first, as if whisper were paused, and the
// HTTP server keeps priority over both. nice execs whisper-cli, so cancelling
// the context still kills whisper itself.
func whisperCommand(args ...string) []string {
	if nice, err := exec.LookPath("nice"); err == nil {
		return append([]string{nice, "-n", "19", "whisper-cli"}, args...)
	}
	return append([]string{"whisper-cli"}, args...)
}

func whisperModelPath() string {
	if p := os.Getenv("WHISPER_MODEL_PATH"); p != "" {
		return p
	}
	return "/models/ggml-small.bin"
}

func parseTimestampToSeconds(ts string) float64 {
	if ts == "" {
		return 0.0
	}

	normalized := strings.Replace(ts, ",", ".", 1)

	parts := strings.Split(normalized, ":")
	if len(parts) != 3 {
		return 0.0
	}

	hours, err := strconv.ParseFloat(parts[0], 64)
	if err != nil {
		return 0.0
	}

	minutes, err := strconv.ParseFloat(parts[1], 64)
	if err != nil {
		return 0.0
	}

	seconds, err := strconv.ParseFloat(parts[2], 64)
	if err != nil {
		return 0.0
	}

	return hours*3600 + minutes*60 + seconds
}

type whisperJSON struct {
	Transcription []whisperSegment `json:"transcription"`
}

type whisperSegment struct {
	Timestamps whisperTimestamps `json:"timestamps"`
	Text       string            `json:"text"`
}

type whisperTimestamps struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func parseWhisperJSON(jsonPath string) ([]TranscriptSegment, error) {
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("read whisper JSON: %w", err)
	}

	var result whisperJSON
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("parse whisper JSON: %w", err)
	}

	segments := make([]TranscriptSegment, 0)
	for _, seg := range result.Transcription {
		text := strings.TrimSpace(seg.Text)
		if text == "" {
			continue
		}
		segments = append(segments, TranscriptSegment{
			Start: parseTimestampToSeconds(seg.Timestamps.From),
			End:   parseTimestampToSeconds(seg.Timestamps.To),
			Text:  text,
		})
	}

	return segments, nil
}
