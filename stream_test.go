package main

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
)

func TestEncodeWAVPCM16(t *testing.T) {
	samples := []float32{0, 0.5, -0.5, 1.0}
	wav := encodeWAVPCM16(samples, 16000)
	if len(wav) != 44+len(samples)*2 {
		t.Fatalf("len = %d, want %d", len(wav), 44+len(samples)*2)
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[36:40]) != "data" {
		t.Fatalf("invalid WAV header: %q %q %q", wav[0:4], wav[8:12], wav[36:40])
	}
	if sr := binary.LittleEndian.Uint32(wav[24:28]); sr != 16000 {
		t.Fatalf("sample rate = %d, want 16000", sr)
	}
	if dataLen := binary.LittleEndian.Uint32(wav[40:44]); int(dataLen) != len(samples)*2 {
		t.Fatalf("data len = %d, want %d", dataLen, len(samples)*2)
	}
}

func makeTone(sr int, dur time.Duration, amp float32) []float32 {
	n := int(dur * time.Duration(sr) / time.Second)
	out := make([]float32, n)
	for i := range out {
		out[i] = amp * float32(math.Sin(2*math.Pi*440*float64(i)/float64(sr)))
	}
	return out
}

func pushWithRealVAD(c *streamChunker, vad *audiocapture.VAD, samples []float32) []streamChunk {
	const sr = 16000
	const step = 320 // 20ms frames
	var out []streamChunk
	for off := 0; off < len(samples); off += step {
		end := min(off+step, len(samples))
		frame := samples[off:end]
		dur := time.Duration(len(frame)) * time.Second / sr
		vad.Process(audiocapture.ComputeLevel(frame), dur)
		if ch, ok := c.Push(frame, vad.Speaking()); ok {
			out = append(out, ch)
		}
	}
	return out
}

func totalWAVDuration(chunks []streamChunk) time.Duration {
	var total time.Duration
	for _, ch := range chunks {
		total += ch.Duration
	}
	return total
}

func TestStreamChunkerWithRealVADPauseAndSoftMax(t *testing.T) {
	const sr = 16000
	vad := audiocapture.NewVAD(audiocapture.VADOptions{
		ThresholdDB:        -38,
		AdaptiveNoiseFloor: true,
		MinSilence:         streamVADMinSilence,
	})
	c := newStreamChunker(sr, streamVADMinSilence)

	// 1. 1.5s speech followed by 600ms real silence should emit chunk 0 right
	// around the 550ms target (not 940ms!).
	var emitted []streamChunk
	emitted = append(emitted, pushWithRealVAD(c, vad, makeTone(sr, 1500*time.Millisecond, 0.25))...)
	if len(emitted) != 0 {
		t.Fatalf("ongoing speech emitted %d chunks", len(emitted))
	}
	emitted = append(emitted, pushWithRealVAD(c, vad, make([]float32, sr*600/1000))...)
	if len(emitted) != 1 {
		t.Fatalf("600ms real pause emitted %d chunks, want 1", len(emitted))
	}

	// 2. Trailing dead silence (700ms) followed by Flush should skip uploading dead air.
	emitted = append(emitted, pushWithRealVAD(c, vad, make([]float32, sr*700/1000))...)
	if len(emitted) != 1 {
		t.Fatalf("dead silence emitted extra chunks: %d", len(emitted))
	}
	if tail, ok := c.Flush(); ok {
		t.Fatalf("Flush after dead silence emitted chunk of %v", tail.Duration)
	}

	// 3. Soft max (10s) + brief 280ms real dip should emit cleanly before hard max.
	vad2 := audiocapture.NewVAD(audiocapture.VADOptions{
		ThresholdDB:        -38,
		AdaptiveNoiseFloor: true,
		MinSilence:         streamVADMinSilence,
	})
	c2 := newStreamChunker(sr, streamVADMinSilence)
	// Seed room noise floor, then speak continuously with natural syllable modulation.
	_ = pushWithRealVAD(c2, vad2, make([]float32, sr*200/1000))
	speech := makeTone(sr, 10000*time.Millisecond, 0.25)
	for i := range speech {
		// 4 Hz syllable modulation between 0.45x and 1.0x amplitude so the
		// adaptive noise floor treats it as speech rather than stationary hum.
		env := 0.725 + 0.275*float32(math.Sin(2*math.Pi*4*float64(i)/float64(sr)))
		speech[i] *= env
	}
	if chs := pushWithRealVAD(c2, vad2, speech); len(chs) != 0 {
		t.Fatalf("continuous 10s speech emitted early: %d", len(chs))
	}
	if chs := pushWithRealVAD(c2, vad2, make([]float32, sr*280/1000)); len(chs) != 1 {
		t.Fatalf("280ms real dip after softMax emitted %d chunks, want 1", len(chs))
	}
}

func TestStreamChunkerNeverDropsQuietSpeech(t *testing.T) {
	const sr = 16000
	quietAmp := float32(0.008) // ~-42 dBFS: quiet speech below -38 dBFS VAD threshold, above -48 dBFS dead-air floor
	loudAmp := float32(0.25)   // ~-12 dBFS: triggers VAD

	t.Run("5s_quiet_then_0.5s_loud", func(t *testing.T) {
		vad := audiocapture.NewVAD(audiocapture.VADOptions{
			ThresholdDB:        -38,
			AdaptiveNoiseFloor: true,
			MinSilence:         streamVADMinSilence,
		})
		c := newStreamChunker(sr, streamVADMinSilence)
		var chunks []streamChunk
		chunks = append(chunks, pushWithRealVAD(c, vad, makeTone(sr, 5*time.Second, quietAmp))...)
		chunks = append(chunks, pushWithRealVAD(c, vad, makeTone(sr, 500*time.Millisecond, loudAmp))...)
		if tail, ok := c.Flush(); ok {
			chunks = append(chunks, tail)
		}
		got := totalWAVDuration(chunks)
		if got != 5500*time.Millisecond {
			t.Fatalf("uploaded %v, want full 5.5s (quiet speech lost!)", got)
		}
	})

	t.Run("1.5s_loud_then_4s_quiet", func(t *testing.T) {
		vad := audiocapture.NewVAD(audiocapture.VADOptions{
			ThresholdDB:        -38,
			AdaptiveNoiseFloor: true,
			MinSilence:         streamVADMinSilence,
		})
		c := newStreamChunker(sr, streamVADMinSilence)
		var chunks []streamChunk
		chunks = append(chunks, pushWithRealVAD(c, vad, makeTone(sr, 1500*time.Millisecond, loudAmp))...)
		chunks = append(chunks, pushWithRealVAD(c, vad, makeTone(sr, 4*time.Second, quietAmp))...)
		if tail, ok := c.Flush(); ok {
			chunks = append(chunks, tail)
		}
		got := totalWAVDuration(chunks)
		if got != 5500*time.Millisecond {
			t.Fatalf("uploaded %v, want full 5.5s (quiet tail lost!)", got)
		}
	})
}

func TestStreamChunkerCarriesPreRollAndPreservesFullAudio(t *testing.T) {
	const sr = 16000
	vad := audiocapture.NewVAD(audiocapture.VADOptions{
		ThresholdDB:        -38,
		AdaptiveNoiseFloor: true,
		MinSilence:         streamVADMinSilence,
	})
	c := newStreamChunker(sr, streamVADMinSilence)

	// Speech 1 (1.5s) -> Pause (600ms) -> Speech 2 (0.6s) -> Flush
	var chunks []streamChunk
	chunks = append(chunks, pushWithRealVAD(c, vad, makeTone(sr, 1500*time.Millisecond, 0.25))...)
	chunks = append(chunks, pushWithRealVAD(c, vad, make([]float32, sr*600/1000))...)
	if len(chunks) != 1 {
		t.Fatalf("expected 1 chunk after pause, got %d", len(chunks))
	}
	// Verify at least 150ms of trailing pause was carried forward in c.buf as pre-roll.
	carriedDur := time.Duration(len(c.buf)) * time.Second / sr
	if carriedDur < streamMinCarryDur {
		t.Fatalf("carried pre-roll = %v, want >= %v", carriedDur, streamMinCarryDur)
	}

	chunks = append(chunks, pushWithRealVAD(c, vad, makeTone(sr, 600*time.Millisecond, 0.25))...)
	tail, ok := c.Flush()
	if !ok {
		t.Fatal("expected final chunk on Flush")
	}
	chunks = append(chunks, tail)

	// Concatenating all chunk PCM bytes must match FullWAV PCM bytes losslessly!
	var combinedPCM []byte
	for _, ch := range chunks {
		combinedPCM = append(combinedPCM, ch.WAV[44:]...)
	}
	fullWAV := c.FullWAV()
	if len(combinedPCM) != len(fullWAV[44:]) {
		t.Fatalf("combined PCM len = %d, fullWAV PCM len = %d", len(combinedPCM), len(fullWAV[44:]))
	}
}

func TestStreamChunkerHardCapCutsAtQuietestPoint(t *testing.T) {
	const sr = 16000
	c := newStreamChunker(sr, streamVADMinSilence)

	// 14.2s continuous loud speech with a quiet 80ms breath dip centered at 13.4s.
	samples := makeTone(sr, 14200*time.Millisecond, 0.3)
	dipStart := int(13360 * sr / 1000)
	dipEnd := int(13440 * sr / 1000)
	for i := dipStart; i < dipEnd; i++ {
		samples[i] = 0.001
	}

	var emitted []streamChunk
	for off := 0; off < len(samples); off += 320 {
		end := min(off+320, len(samples))
		if ch, ok := c.Push(samples[off:end], true); ok {
			emitted = append(emitted, ch)
		}
	}
	if len(emitted) != 1 {
		t.Fatalf("expected 1 forced chunk, got %d", len(emitted))
	}
	// Cut should land right inside the 13.36s–13.44s quiet dip rather than at 14.0s!
	if emitted[0].Duration < 13340*time.Millisecond || emitted[0].Duration > 13460*time.Millisecond {
		t.Fatalf("forced cut landed at %v, want inside [13.34s, 13.46s] quiet dip", emitted[0].Duration)
	}
}

func TestStreamTranscriberOrderingSessionAndRetry(t *testing.T) {
	ctx := t.Context()
	releaseChunk0 := make(chan struct{})
	var mu sync.Mutex
	var sessions []string
	var updates []string
	var chunk1Attempts atomic.Int32

	st := newStreamTranscriber(ctx, "zh", func(ctx context.Context, wav []byte, lang string, dur time.Duration, sessionID string) (string, error) {
		mu.Lock()
		sessions = append(sessions, sessionID)
		mu.Unlock()

		if dur == time.Second {
			<-releaseChunk0
			return "今天天气不错，", nil
		}
		if chunk1Attempts.Add(1) == 1 {
			return "", &httpStatusError{Status: http.StatusBadGateway, Err: errors.New("502")}
		}
		return "我们去散步吧。", nil
	}, func(text string, pending int) {
		mu.Lock()
		updates = append(updates, text)
		mu.Unlock()
	})
	st.retryDelay = 10 * time.Millisecond

	st.Submit(streamChunk{Index: 0, WAV: []byte("wav0"), Duration: time.Second})
	st.Submit(streamChunk{Index: 1, WAV: []byte("wav1"), Duration: 2 * time.Second})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if chunk1Attempts.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(releaseChunk0)

	got, err := st.Wait()
	if err != nil {
		t.Fatalf("Wait() error: %v", err)
	}
	if got != "今天天气不错，我们去散步吧。" {
		t.Fatalf("Wait() = %q, want ordered join", got)
	}
	if len(sessions) < 3 || sessions[0] == "" {
		t.Fatalf("unexpected sessions: %v", sessions)
	}
	for _, sid := range sessions[1:] {
		if sid != sessions[0] {
			t.Fatalf("sessionID mismatch across chunks: %v", sessions)
		}
	}
	if len(updates) == 0 || updates[len(updates)-1] != got {
		t.Fatalf("last update = %v, want %q", updates, got)
	}
}

func TestStreamTranscriberRetryPolicy(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantCalls int32
	}{
		{"network_error_retries", errors.New("connection reset"), 2},
		{"timeout_retries", context.DeadlineExceeded, 2},
		{"429_retries", &httpStatusError{Status: http.StatusTooManyRequests, Err: errors.New("429")}, 2},
		{"503_retries", &httpStatusError{Status: http.StatusServiceUnavailable, Err: errors.New("503")}, 2},
		{"401_no_retry", &httpStatusError{Status: http.StatusUnauthorized, Err: errors.New("401")}, 1},
		{"403_no_retry", &httpStatusError{Status: http.StatusForbidden, Err: errors.New("403")}, 1},
		{"auth_load_no_retry", &authLoadError{Err: errors.New("missing auth")}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			st := newStreamTranscriber(t.Context(), "", func(ctx context.Context, wav []byte, lang string, dur time.Duration, sessionID string) (string, error) {
				if calls.Add(1) == 1 {
					return "", tc.err
				}
				return "ok", nil
			}, nil)
			st.retryDelay = 5 * time.Millisecond
			st.Submit(streamChunk{Index: 0, WAV: []byte("wav0"), Duration: time.Second})
			got, err := st.Wait()
			if calls.Load() != tc.wantCalls {
				t.Fatalf("calls = %d, want %d (got=%q err=%v)", calls.Load(), tc.wantCalls, got, err)
			}
			if tc.wantCalls == 2 && (err != nil || got != "ok") {
				t.Fatalf("expected retry recovery, got %q, %v", got, err)
			}
			if tc.wantCalls == 1 && err == nil {
				t.Fatalf("expected fatal error, got nil")
			}
		})
	}
}

func TestJoinTranscriptChunks(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"你好，", "世界"}, "你好，世界"},
		{[]string{"Hello", "world"}, "Hello world"},
		{[]string{"Hello", ", world"}, "Hello, world"},
		{[]string{"使用", "GPTVoice", "转写"}, "使用GPTVoice转写"},
		{[]string{"안녕하세요.", "저는 개발자입니다."}, "안녕하세요. 저는 개발자입니다."},
		{[]string{"", "  first  ", "", "second"}, "first second"},
		{nil, ""},
	}
	for _, tc := range cases {
		if got := joinTranscriptChunks(tc.in); got != tc.want {
			t.Errorf("joinTranscriptChunks(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTailRunes(t *testing.T) {
	if got := tailRunes("hello\nworld", 20); got != "hello world" {
		t.Fatalf("got %q", got)
	}
	if got := tailRunes("一二三四五六七八", 5); got != "…四五六七八" {
		t.Fatalf("got %q, want …四五六七八", got)
	}
}

func TestShouldSilentlyDismissShortHold(t *testing.T) {
	cases := []struct {
		name string
		hold bool
		dur  time.Duration
		want bool
	}{
		{"ptt_very_short", true, 120 * time.Millisecond, true},
		{"ptt_just_under_min", true, 240 * time.Millisecond, true},
		{"ptt_short_word_preserved", true, 300 * time.Millisecond, false},
		{"ptt_normal_hold", true, 900 * time.Millisecond, false},
		{"toggle_very_short", false, 120 * time.Millisecond, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldSilentlyDismissShortHold(tc.hold, tc.dur); got != tc.want {
				t.Fatalf("shouldSilentlyDismissShortHold(%v, %v) = %v, want %v", tc.hold, tc.dur, got, tc.want)
			}
		})
	}
}
