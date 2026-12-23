package main

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/plugins/audiocapture"
)

const (
	// streamVADMinSilence is passed explicitly to audiocapture.VADOptions so the
	// chunker knows the exact VAD hangover and can measure true silence duration.
	streamVADMinSilence = 250 * time.Millisecond

	streamPauseDur          = 550 * time.Millisecond
	streamMinChunkDur       = 1200 * time.Millisecond
	streamSoftMaxDur        = 10 * time.Second
	streamHardMaxDur        = 14 * time.Second
	streamBriefDipDur       = 250 * time.Millisecond
	streamPauseCutSearchDur = 600 * time.Millisecond
	streamHardCutSearchDur  = 1500 * time.Millisecond
	streamMinCarryDur       = 150 * time.Millisecond
	streamCutWindowDur      = 20 * time.Millisecond
	streamDeadAirPeakDB     = -48.0
	streamMaxConcurrency    = 2
)

// encodeWAVPCM16 encodes mono float32 samples into an in-memory PCM16 WAV buffer.
func encodeWAVPCM16(samples []float32, sampleRate int) []byte {
	const (
		numChannels   = 1
		bitsPerSample = 16
		headerSize    = 44
	)
	if sampleRate <= 0 {
		sampleRate = audiocapture.PresetSpeech.SampleRate
	}
	dataSize := len(samples) * 2
	buf := make([]byte, headerSize+dataSize)

	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(buf[20:22], 1)  // PCM audio format
	binary.LittleEndian.PutUint16(buf[22:24], numChannels)
	binary.LittleEndian.PutUint32(buf[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(sampleRate*numChannels*(bitsPerSample/8)))
	binary.LittleEndian.PutUint16(buf[32:34], numChannels*(bitsPerSample/8))
	binary.LittleEndian.PutUint16(buf[34:36], bitsPerSample)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))

	audiocapture.Float32ToPCM16(buf[headerSize:], samples)
	return buf
}

type streamChunk struct {
	Index    int
	WAV      []byte
	Duration time.Duration
}

// streamChunker partitions a continuous mono float32 audio stream into lossless
// WAV chunks using VAD only to choose clean split points, never to discard
// audio. It also retains the complete recording for single-upload fallback.
type streamChunker struct {
	sampleRate       int
	vadMinSilence    int
	pauseWaitSamples int
	briefDipWait     int
	minChunkSamples  int
	softMaxSamples   int
	hardMaxSamples   int
	pauseSearchSpan  int
	hardSearchSpan   int
	minCarrySamples  int
	cutWindowSamples int

	full               []float32
	buf                []float32
	chunkHasSpeech     bool
	silenceAfterSpeech int
	emittedCount       int
	everSpoke          bool
}

func newStreamChunker(sampleRate int, vadMinSilence time.Duration) *streamChunker {
	if sampleRate <= 0 {
		sampleRate = audiocapture.PresetSpeech.SampleRate
	}
	if vadMinSilence < 0 {
		vadMinSilence = 0
	}
	toSamples := func(d time.Duration) int {
		return int(d * time.Duration(sampleRate) / time.Second)
	}
	pauseWait := max(time.Duration(0), streamPauseDur-vadMinSilence)
	briefDipWait := max(time.Duration(0), streamBriefDipDur-vadMinSilence)
	cutWin := max(1, toSamples(streamCutWindowDur))
	return &streamChunker{
		sampleRate:       sampleRate,
		vadMinSilence:    toSamples(vadMinSilence),
		pauseWaitSamples: toSamples(pauseWait),
		briefDipWait:     toSamples(briefDipWait),
		minChunkSamples:  toSamples(streamMinChunkDur),
		softMaxSamples:   toSamples(streamSoftMaxDur),
		hardMaxSamples:   toSamples(streamHardMaxDur),
		pauseSearchSpan:  toSamples(streamPauseCutSearchDur),
		hardSearchSpan:   toSamples(streamHardCutSearchDur),
		minCarrySamples:  toSamples(streamMinCarryDur),
		cutWindowSamples: cutWin,
	}
}

func (c *streamChunker) Push(samples []float32, speaking bool) (streamChunk, bool) {
	if len(samples) == 0 {
		return streamChunk{}, false
	}
	c.full = append(c.full, samples...)
	c.buf = append(c.buf, samples...)

	if speaking {
		c.everSpoke = true
		c.chunkHasSpeech = true
		c.silenceAfterSpeech = 0
	} else if c.chunkHasSpeech {
		c.silenceAfterSpeech += len(samples)
	}

	switch {
	case len(c.buf) >= c.hardMaxSamples:
		return c.emitSplit(c.hardSearchSpan), true
	case c.chunkHasSpeech && len(c.buf) >= c.softMaxSamples && !speaking && c.silenceAfterSpeech >= c.briefDipWait:
		span := min(c.pauseSearchSpan, c.silenceAfterSpeech+c.vadMinSilence)
		return c.emitSplit(span), true
	case c.chunkHasSpeech && len(c.buf) >= c.minChunkSamples && !speaking && c.silenceAfterSpeech >= c.pauseWaitSamples:
		span := min(c.pauseSearchSpan, c.silenceAfterSpeech+c.vadMinSilence)
		return c.emitSplit(span), true
	default:
		return streamChunk{}, false
	}
}

func (c *streamChunker) Flush() (streamChunk, bool) {
	if len(c.buf) == 0 {
		return streamChunk{}, false
	}
	// If earlier chunks already uploaded and the remaining tail is dead silence
	// (below the quiet-speech floor), skip uploading it for an instant finish.
	if c.emittedCount > 0 && !c.chunkHasSpeech {
		if audiocapture.ComputeLevel(c.buf).PeakDB < streamDeadAirPeakDB {
			c.buf = c.buf[:0]
			return streamChunk{}, false
		}
	}
	chunk := c.buildChunk(c.buf)
	c.buf = c.buf[:0]
	c.chunkHasSpeech = false
	c.silenceAfterSpeech = 0
	return chunk, true
}

// emitSplit cuts c.buf at the quietest 20ms frame within the trailing
// searchSpan while leaving at least minCarrySamples in c.buf as pre-roll for
// the next chunk so words starting near the boundary are never clipped.
func (c *streamChunker) emitSplit(searchSpan int) streamChunk {
	cutEnd := len(c.buf) - c.minCarrySamples
	if cutEnd <= c.cutWindowSamples {
		cutEnd = len(c.buf)
	}
	if searchSpan < c.cutWindowSamples {
		searchSpan = c.cutWindowSamples
	}
	cutStart := max(0, len(c.buf)-searchSpan)
	if cutStart >= cutEnd {
		cutStart = max(0, cutEnd-c.cutWindowSamples)
	}
	// Never emit an empty prefix.
	minCut := min(len(c.buf), max(c.cutWindowSamples, c.minChunkSamples/2))
	if cutStart < minCut && cutEnd > minCut {
		cutStart = minCut
	}

	cutPos := findQuietestCut(c.buf, cutStart, cutEnd, c.cutWindowSamples)
	chunk := c.buildChunk(c.buf[:cutPos])

	// Carry the post-cut tail forward losslessly as pre-roll for the next chunk.
	rem := copy(c.buf, c.buf[cutPos:])
	c.buf = c.buf[:rem]
	c.chunkHasSpeech = false
	c.silenceAfterSpeech = 0
	return chunk
}

// findQuietestCut returns the midpoint of the lowest-energy window of length
// winSize within samples[start:end].
func findQuietestCut(samples []float32, start, end, winSize int) int {
	if end <= start {
		return end
	}
	if winSize <= 1 || end-start <= winSize {
		return (start + end) / 2
	}
	step := max(1, winSize/2)
	bestEnergy := math.Inf(1)
	bestMid := (start + end) / 2
	for pos := start; pos+winSize <= end; pos += step {
		var energy float64
		for _, s := range samples[pos : pos+winSize] {
			f := float64(s)
			energy += f * f
		}
		if energy <= bestEnergy {
			bestEnergy = energy
			bestMid = pos + winSize/2
		}
	}
	return bestMid
}

func (c *streamChunker) buildChunk(samples []float32) streamChunk {
	idx := c.emittedCount
	c.emittedCount++
	dur := time.Duration(len(samples)) * time.Second / time.Duration(c.sampleRate)
	return streamChunk{
		Index:    idx,
		WAV:      encodeWAVPCM16(samples, c.sampleRate),
		Duration: dur,
	}
}

func (c *streamChunker) FullWAV() []byte {
	if len(c.full) == 0 {
		return nil
	}
	return encodeWAVPCM16(c.full, c.sampleRate)
}

func (c *streamChunker) EverSpoke() bool { return c.everSpoke }

func (c *streamChunker) EmittedCount() int { return c.emittedCount }

func (c *streamChunker) TotalDuration() time.Duration {
	return time.Duration(len(c.full)) * time.Second / time.Duration(c.sampleRate)
}

type wavTranscribeFunc func(ctx context.Context, wav []byte, language string, duration time.Duration, sessionID string) (string, error)

// streamTranscriber runs chunk transcriptions concurrently (bounded) and
// emits ordered live transcripts as chunks complete.
type streamTranscriber struct {
	ctx        context.Context
	language   string
	sessionID  string
	fn         wavTranscribeFunc
	onUpdate   func(text string, pending int)
	retryDelay time.Duration
	sem        chan struct{}

	wg       sync.WaitGroup
	mu       sync.Mutex
	results  []string
	pending  int
	firstErr error
}

func newStreamTranscriber(
	ctx context.Context,
	language string,
	fn wavTranscribeFunc,
	onUpdate func(text string, pending int),
) *streamTranscriber {
	if fn == nil {
		fn = transcribeWAV
	}
	return &streamTranscriber{
		ctx:        ctx,
		language:   language,
		sessionID:  newUUID(),
		fn:         fn,
		onUpdate:   onUpdate,
		retryDelay: 250 * time.Millisecond,
		sem:        make(chan struct{}, streamMaxConcurrency),
	}
}

func (st *streamTranscriber) SessionID() string { return st.sessionID }

func (st *streamTranscriber) Submit(chunk streamChunk) {
	if len(chunk.WAV) == 0 {
		return
	}
	st.mu.Lock()
	if chunk.Index >= len(st.results) {
		grown := make([]string, chunk.Index+1)
		copy(grown, st.results)
		st.results = grown
	}
	st.pending++
	pending := st.pending
	current := joinTranscriptChunks(st.results)
	st.mu.Unlock()

	if st.onUpdate != nil {
		st.onUpdate(current, pending)
	}

	st.wg.Add(1)
	go func() {
		defer st.wg.Done()
		select {
		case st.sem <- struct{}{}:
			defer func() { <-st.sem }()
		case <-st.ctx.Done():
			st.finishChunk(chunk.Index, "", context.Canceled)
			return
		}

		text, err := st.transcribeWithRetry(chunk)
		st.finishChunk(chunk.Index, text, err)
	}()
}

func (st *streamTranscriber) transcribeWithRetry(chunk streamChunk) (string, error) {
	text, err := st.fn(st.ctx, chunk.WAV, st.language, chunk.Duration, st.sessionID)
	if err == nil || !isRetryableTranscribeErr(st.ctx, err) {
		return text, err
	}
	delay := st.retryDelay
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusTooManyRequests {
		delay = max(delay*2, 500*time.Millisecond)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-st.ctx.Done():
		return "", context.Canceled
	case <-timer.C:
	}
	return st.fn(st.ctx, chunk.WAV, st.language, chunk.Duration, st.sessionID)
}

func isFatalTranscribeErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	var authErr *authLoadError
	if errors.As(err, &authErr) {
		return true
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return httpErr.Status == http.StatusUnauthorized ||
			httpErr.Status == http.StatusForbidden ||
			httpErr.Status == http.StatusBadRequest
	}
	return false
}

func isRetryableTranscribeErr(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || isFatalTranscribeErr(err) {
		return false
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return httpErr.Status == http.StatusTooManyRequests || httpErr.Status >= http.StatusInternalServerError
	}
	// Network errors and per-request timeouts while the parent ctx is still active.
	return true
}

func (st *streamTranscriber) finishChunk(index int, text string, err error) {
	st.mu.Lock()
	if err != nil {
		if st.firstErr == nil {
			st.firstErr = err
		}
	} else if index >= 0 && index < len(st.results) {
		st.results[index] = strings.TrimSpace(text)
	}
	st.pending--
	pending := st.pending
	joined := joinTranscriptChunks(st.results)
	st.mu.Unlock()

	if st.onUpdate != nil && st.ctx.Err() == nil {
		st.onUpdate(joined, pending)
	}
}

func (st *streamTranscriber) Wait() (string, error) {
	st.wg.Wait()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.firstErr != nil {
		return joinTranscriptChunks(st.results), st.firstErr
	}
	return joinTranscriptChunks(st.results), nil
}

// joinTranscriptChunks concatenates chunk transcripts in order, inserting a
// space between space-delimited scripts (Latin, Korean, etc.) while avoiding
// awkward spaces around Chinese/Japanese characters or punctuation.
func joinTranscriptChunks(chunks []string) string {
	var b strings.Builder
	var last string
	for _, raw := range chunks {
		part := strings.TrimSpace(raw)
		if part == "" {
			continue
		}
		if last != "" && needsSpaceBetween(last, part) {
			b.WriteByte(' ')
		}
		b.WriteString(part)
		last = part
	}
	return b.String()
}

func needsSpaceBetween(prev, next string) bool {
	lr, _ := utf8.DecodeLastRuneInString(prev)
	fr, _ := utf8.DecodeRuneInString(next)
	if lr == utf8.RuneError || fr == utf8.RuneError {
		return false
	}
	if isNoSpaceScriptOrPunct(lr) || isNoSpaceScriptOrPunct(fr) {
		return false
	}
	switch fr {
	case '.', ',', '!', '?', ';', ':', ')', ']', '}', '\'', '"':
		return false
	}
	return true
}

func isNoSpaceScriptOrPunct(r rune) bool {
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) {
		return true
	}
	switch r {
	case '，', '。', '！', '？', '、', '；', '：', '（', '）', '【', '】', '《', '》', '「', '」', '『', '』', '“', '”', '‘', '’', '—', '…':
		return true
	}
	return false
}

// tailRunes returns at most maxRunes trailing runes of s (prefixing "…" when
// truncated) so the live HUD always shows the most recently spoken words.
func tailRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	r := []rune(s)
	if len(r) <= maxRunes || maxRunes <= 0 {
		return s
	}
	return "…" + string(r[len(r)-maxRunes:])
}
