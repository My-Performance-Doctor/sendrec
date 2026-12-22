package video

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

// playbackFixture pairs two white flashes with tones. Seeded pink noise between
// them exposes losses that a pure sine wave can hide even at a very low bitrate.
func playbackFixture(t *testing.T, format string, channels int) string {
	t.Helper()
	requireFFmpeg(t)
	const picture = "testsrc2=size=256x144:rate=30:duration=2," +
		"drawbox=0:0:24:24:black:t=fill,drawbox=0:0:24:24:white:t=fill:enable='between(mod(n,30),9,11)'"
	const sound = "anoisesrc=color=pink:amplitude=0.25:seed=42:sample_rate=48000:duration=2," +
		"aeval='val(0)+0.65*sin(2*PI*1000*t)*between(mod(t,1),0.3,0.4)'"
	args := []string{"-f", "lavfi", "-i", picture, "-f", "lavfi", "-i", sound, "-threads", "2", "-ac", strconv.Itoa(channels), "-b:a", "128k"}
	path := t.TempDir() + "/input"
	if format == "webm" {
		path += ".webm"
		args = append(args, "-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-b:v", "180k", "-c:a", "libopus")
	} else {
		path += ".mp4"
		args = append(args, "-c:v", "libx264", "-tag:v", "avc3", "-crf", "23", "-preset", "veryfast", "-c:a", "aac")
	}
	ffmpegFixture(t, append(args, path)...)
	return path
}

// decodedTrack reads the short fixture on its presentation timeline.
func decodedTrack(t *testing.T, path string, args ...string) []byte {
	t.Helper()
	flags := []string{"-nostdin", "-v", "error", "-xerror", "-threads", "2", "-i", path, "-t", "3"}
	cmd := exec.CommandContext(t.Context(), "ffmpeg", append(append(flags, args...), "-")...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	return out
}

// playbackSamples includes silence before a delayed track instead of discarding it.
func playbackSamples(t *testing.T, path string) []int16 {
	t.Helper()
	raw := decodedTrack(t, path, "-vn", "-ac", "1", "-af", "aresample=48000:async=1:first_pts=0", "-f", "s16le")
	samples := make([]int16, len(raw)/2)
	if _, err := binary.Decode(raw, binary.LittleEndian, samples); err != nil {
		t.Fatal(err)
	}
	// Allow one AAC frame of padding and the WebM start offset.
	if len(samples) < 96000-1024 || len(samples) > 96000+1600 {
		t.Fatalf("decoded %d audio samples, want two seconds at 48 kHz", len(samples))
	}
	return samples
}

// audioFidelity measures the noise between the two tones against the decoded
// upload. Including the loud tones would hide losses in the quieter interval.
func audioFidelity(in, out []int16) float64 {
	var signal, loss float64
	for i := 24000; i < 57600; i++ {
		x := float64(in[i])
		delta := x - float64(out[i])
		signal += x * x
		loss += delta * delta
	}
	return 10 * math.Log10(signal/loss)
}

// checkPlaybackAudio compares with a fixed AAC encode on the same build.
// Different FFmpeg versions score differently even on the same input.
func checkPlaybackAudio(t *testing.T, source, playback string, channels int) []int16 {
	t.Helper()
	rate := "64k"
	if channels == 2 {
		rate = "128k"
	}
	control := t.TempDir() + "/control.m4a"
	ffmpegFixture(t, "-i", source, "-vn", "-c:a", "aac", "-b:a", rate, control)
	in, out := playbackSamples(t, source), playbackSamples(t, playback)
	reference := audioFidelity(in, playbackSamples(t, control))
	actual := audioFidelity(in, out)
	t.Logf("audio %.1f dB vs %s AAC %.1f dB", actual, rate, reference)
	// Allow 1 dB for the difference between the default AAC encoder and
	// the fixed target. The dense fixture also has a separate bitrate floor.
	if !(actual >= reference-1 && reference > 0) {
		t.Errorf("audio fidelity %.1f dB fell below the %s reference %.1f dB", actual, rate, reference)
	}
	return out
}

// checkNoiseReduction measures the quiet interval separately from the two
// loud markers. A missing filter and a muted track must both fail.
func checkNoiseReduction(t *testing.T, plain, filtered string, channels int) {
	t.Helper()
	checkPlaybackStreams(t, filtered, channels)
	in, out := playbackSamples(t, plain), playbackSamples(t, filtered)
	checkPlaybackSync(t, playbackPicture(t, filtered), out)
	energy := func(samples []int16) float64 {
		var sum float64
		for _, s := range samples {
			sum += float64(s) * float64(s)
		}
		return sum
	}
	reduction := 10 * math.Log10(energy(in[24000:57600])/energy(out[24000:57600]))
	t.Logf("noise reduction %.1f dB", reduction)
	if !(reduction >= 10) {
		t.Errorf("noise reduction %.1f dB, want at least 10 dB", reduction)
	}
	for _, start := range []int{14400, 62400} {
		if energy(out[start:start+4800]) < 0.5*energy(in[start:start+4800]) {
			t.Errorf("noise filter suppressed the marker at sample %d", start)
		}
	}
}

// checkPlaybackStreams checks the native cadence before the timeline decode.
// Otherwise FFmpeg could silently insert duplicate frames to reach 30 fps.
func checkPlaybackStreams(t *testing.T, path string, channels int) int {
	t.Helper()
	raw, err := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-show_entries",
		"stream=codec_name,codec_tag_string,width,height,avg_frame_rate,nb_frames,channels,sample_rate,bit_rate", "-of", "json", path).Output()
	var media struct {
		Streams []struct {
			Codec                   string `json:"codec_name"`
			CodecTag                string `json:"codec_tag_string"`
			Width, Height, Channels int
			FPS                     string `json:"avg_frame_rate"`
			Frames                  string `json:"nb_frames"`
			Rate                    string `json:"sample_rate"`
			Bitrate                 int    `json:"bit_rate,string"`
		}
	}
	if err != nil {
		t.Fatalf("probe playback: %v", err)
	}
	if err := json.Unmarshal(raw, &media); err != nil {
		t.Fatal(err)
	}
	if len(media.Streams) != 2 {
		t.Fatalf("want audio and video, got %d streams", len(media.Streams))
	}
	v, a := media.Streams[0], media.Streams[1]
	if v.Codec == "aac" {
		v, a = a, v
	}
	if v.Codec != "h264" || v.Width != 256 || v.Height != 144 || v.FPS != "30/1" || v.Frames != "60" {
		t.Fatalf("want 60 H.264 frames at 256x144 and 30 fps, got %+v", v)
	}
	// Returning the original avc3 upload would score perfectly on fidelity
	// while skipping the conversion to a stable frame size.
	if v.CodecTag != "avc1" {
		t.Fatalf("playback codec tag %q, want avc1", v.CodecTag)
	}
	if a.Codec != "aac" || a.Rate != "48000" || a.Channels != channels {
		t.Fatalf("want 48 kHz AAC with %d channels, got %+v", channels, a)
	}
	return a.Bitrate
}

// playbackPicture reads every frame on a 30 fps timeline including any leading
// delay. Probe the original cadence separately so resampling cannot hide a drop.
func playbackPicture(t *testing.T, path string) []byte {
	t.Helper()
	y := decodedTrack(t, path, "-an", "-vf", "fps=30:start_time=0,extractplanes=y", "-threads", "2", "-f", "rawvideo")
	if len(y) != 60*256*144 {
		t.Fatalf("decoded %d luma bytes, want 60 frames at 256x144", len(y))
	}
	return y
}

// checkPlaybackQuality verifies what a player decodes from the final MP4.
func checkPlaybackQuality(t *testing.T, source, playback string, channels int) {
	t.Helper()
	// Only the unfiltered, continuously noisy fixture should need this much
	// audio data. A denoised or silent track can legitimately use less.
	rate := checkPlaybackStreams(t, playback, channels)
	if rate < channels*48000 {
		t.Errorf("audio bitrate %d bps, want at least %d bps on the dense fixture", rate, channels*48000)
	}
	in, out := playbackPicture(t, source), playbackPicture(t, playback)
	var squaredError float64
	for i, pixel := range in {
		delta := float64(pixel) - float64(out[i])
		squaredError += delta * delta
	}
	// CRF 23 gives about 39 dB on this motion pattern. CRF 40 falls below 28.
	psnr := 10 * math.Log10(255*255*float64(len(out))/squaredError)
	file, err := os.Stat(playback)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("luma PSNR %.1f dB, audio %d bps, %d bytes", psnr, rate, file.Size())
	if psnr < 35 {
		t.Errorf("picture fidelity %.1f dB, want at least 35 dB", psnr)
	}

	samples := checkPlaybackAudio(t, source, playback, channels)
	checkPlaybackSync(t, out, samples)
}

// checkPlaybackSync finds each flash and tone independently. Equal durations
// can still hide an offset, a missing tone or drift after the first marker.
func checkPlaybackSync(t *testing.T, out []byte, samples []int16) {
	t.Helper()
	const samplesPerFrame = 48000 / 30
	for second := range 2 {
		flash := 0
		for ; flash < 30; flash++ {
			if out[(second*30+flash)*256*144+8*256+8] > 180 {
				break
			}
		}
		beep := 0
		for ; beep < 48000 && second*48000+beep < len(samples); beep++ {
			if samples[second*48000+beep] > 9500 {
				break
			}
		}
		if flash != 9 || math.Abs(float64(flash*samplesPerFrame-beep)) > samplesPerFrame {
			t.Errorf("second %d: flash at frame %d, tone at sample %d, want frame 9 within one frame of sound", second, flash, beep)
		}
	}
}

// TestPlaybackQuality measures the files produced by both real playback workers.
func TestPlaybackQuality(t *testing.T) {
	for _, tc := range []struct {
		name, format string
		channels     int
		convert      func(context.Context, string, string, string) error
	}{
		{"mono_MP4", "mp4", 1, transcodeToIOSCompatible},
		{"stereo_MP4", "mp4", 2, transcodeToIOSCompatible},
		{"mono_WebM", "webm", 1, transcodeToMP4},
		{"stereo_WebM", "webm", 2, transcodeToMP4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := playbackFixture(t, tc.format, tc.channels)
			output := t.TempDir() + "/playback.mp4"
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := tc.convert(ctx, input, output, ""); err != nil {
				t.Fatal(err)
			}
			checkPlaybackQuality(t, input, output, tc.channels)
			// The runtime image supplies the model. The host suite needs no downloads.
			if model := os.Getenv("SENDREC_TEST_RNNOISE_MODEL"); model != "" {
				t.Run("noise_reduction", func(t *testing.T) {
					filtered := t.TempDir() + "/filtered.mp4"
					if err := tc.convert(ctx, input, filtered, "arnndn=m="+model); err != nil {
						t.Fatal(err)
					}
					checkNoiseReduction(t, output, filtered, tc.channels)
				})
			}
		})
	}
}
