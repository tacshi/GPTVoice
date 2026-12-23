package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/gorilla/websocket"
)

const (
	// liveDictationURL is ChatGPT's streaming dictation WebSocket endpoint,
	// the same one the ChatGPT desktop/web apps use for Live Dictation.
	liveDictationURL = "wss://chatgpt.com/backend-api/dictation/stream?dictation_surface=composer&client_type=desktop"

	liveDictationConnectTimeout = 10 * time.Second
	liveDictationFinishTimeout  = 8 * time.Second
	liveDictationWriteTimeout   = 5 * time.Second
	liveDictationMaxPendingData = 4 << 20
	liveDictationQueueFrames    = 1024
)

var errLiveFinishTimeout = errors.New("转写响应超时，请检查网络连接")

// dialLiveDictation is a variable so tests can substitute a loopback server.
var dialLiveDictation = dialDictationStream

func dialDictationStream(ctx context.Context) (*websocket.Conn, error) {
	auth, err := loadAuth()
	if err != nil {
		return nil, err
	}
	headers := http.Header{}
	applyCodexHeaders(&http.Request{Header: headers}, auth)
	dialer := websocket.Dialer{
		Proxy: systemProxyFunc,
		NetDialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		HandshakeTimeout: liveDictationConnectTimeout,
		Subprotocols:     []string{"chatgpt-dictation", "codex-desktop"},
	}
	conn, resp, err := dialer.DialContext(ctx, liveDictationURL, headers)
	if err != nil {
		if resp != nil {
			var body []byte
			if resp.Body != nil {
				body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
			}
			return nil, &httpStatusError{Status: resp.StatusCode, Err: formatHTTPError(resp.StatusCode, body)}
		}
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		return nil, fmt.Errorf("无法连接 ChatGPT，请检查网络后重试：%w", err)
	}
	return conn, nil
}

type liveSessionStart struct {
	Type               string            `json:"type"`
	DictationSessionID string            `json:"dictation_session_id"`
	AttemptID          string            `json:"attempt_id"`
	Config             liveSessionConfig `json:"config"`
}

type liveSessionConfig struct {
	Language               string        `json:"language,omitempty"`
	InputAudioFormat       string        `json:"input_audio_format"`
	SampleRateHz           int           `json:"sample_rate_hz"`
	NumChannels            int           `json:"num_channels"`
	MaxBufferSizeBytes     int           `json:"max_buffer_size_bytes"`
	MaxUtteranceDurationMs int           `json:"max_utterance_duration_ms"`
	SessionTTLMs           int           `json:"session_ttl_ms"`
	ProviderMode           string        `json:"provider_mode"`
	TranscriptDeliveryMode string        `json:"transcript_delivery_mode"`
	VAD                    liveVADConfig `json:"vad"`
}

type liveVADConfig struct {
	Type              string  `json:"type"`
	Threshold         float64 `json:"threshold"`
	PrefixPaddingMs   int     `json:"prefix_padding_ms"`
	SilenceDurationMs int     `json:"silence_duration_ms"`
}

type clientAudioAppend struct {
	Type  string `json:"type"`
	Audio string `json:"audio"`
}

type dictationServerEvent struct {
	Type        string                `json:"type"`
	UtteranceID string                `json:"utterance_id"`
	Revision    int                   `json:"revision"`
	Text        string                `json:"text"`
	Fatal       bool                  `json:"fatal"`
	Error       *dictationEventError  `json:"error"`
	Session     *dictationSessionInfo `json:"session"`
}

type dictationEventError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type dictationSessionInfo struct {
	Status string `json:"status"`
}

type transcriptUtterance struct {
	partial    string
	partialRev int
	hasPartial bool
	final      string
	finalRev   int
	hasFinal   bool
}

// liveTranscript accumulates ordered utterance updates from the streaming
// dictation protocol, ignoring stale revisions and partials superseded by a
// final transcript.
type liveTranscript struct {
	order []string
	items map[string]*transcriptUtterance
}

func (t *liveTranscript) ensure(utteranceID string) *transcriptUtterance {
	if t.items == nil {
		t.items = map[string]*transcriptUtterance{}
	}
	item := t.items[utteranceID]
	if item == nil {
		item = &transcriptUtterance{}
		t.items[utteranceID] = item
		t.order = append(t.order, utteranceID)
	}
	return item
}

func (t *liveTranscript) apply(ev dictationServerEvent) bool {
	if ev.UtteranceID == "" {
		return false
	}
	switch ev.Type {
	case "transcript.segment":
		item := t.ensure(ev.UtteranceID)
		if item.hasFinal || (item.hasPartial && ev.Revision < item.partialRev) {
			return false
		}
		text := strings.TrimSpace(ev.Text)
		hadPartial := item.hasPartial
		prev := item.partial
		// Always advance the revision, even when the text is unchanged:
		// a delayed older revision must not regress the preview later.
		item.partial = text
		item.partialRev = ev.Revision
		item.hasPartial = true
		return !hadPartial || prev != text
	case "transcript.final":
		item := t.ensure(ev.UtteranceID)
		if item.hasFinal && ev.Revision < item.finalRev {
			return false
		}
		item.final = strings.TrimSpace(ev.Text)
		item.finalRev = ev.Revision
		item.hasFinal = true
		item.partial = ""
		item.hasPartial = false
		return true
	default:
		return false
	}
}

// text joins finalized utterances and, when includePartial is true, the
// in-progress transcript of the latest utterance.
func (t *liveTranscript) text(includePartial bool) string {
	parts := make([]string, 0, len(t.order))
	for _, id := range t.order {
		item := t.items[id]
		if item.hasFinal {
			if item.final != "" {
				parts = append(parts, item.final)
			}
			continue
		}
		if includePartial && item.partial != "" {
			parts = append(parts, item.partial)
		}
	}
	return joinTranscriptChunks(parts)
}

func (t *liveTranscript) hasUnfinalized() bool {
	for _, id := range t.order {
		item := t.items[id]
		if !item.hasFinal && item.partial != "" {
			return true
		}
	}
	return false
}

// shouldFallbackAfterLiveError reports whether a failed live session should
// retry via the full-recording upload. Auth failures (missing login or HTTP
// 401) cannot succeed on the upload endpoint either, so they are surfaced
// directly instead of sending a doomed duplicate request. Other errors
// (403, network, transcript failures) may still work via the upload.
func shouldFallbackAfterLiveError(err error) bool {
	if err == nil {
		return false
	}
	var authErr *authLoadError
	if errors.As(err, &authErr) {
		return false
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusUnauthorized {
		return false
	}
	return true
}

// liveDictation is one streaming dictation WebSocket session. Audio is queued
// by Append without blocking the caller; a dedicated writer goroutine owns all
// connection writes, while a reader goroutine turns server transcript events
// into live previews and the final transcript.
type liveDictation struct {
	ctx           context.Context
	parentCtx     context.Context
	cancel        context.CancelFunc
	dial          func(context.Context) (*websocket.Conn, error)
	language      string
	sampleRate    int
	finishTimeout time.Duration
	sessionID     string
	attemptID     string
	onUpdate      func(string)

	mu          sync.Mutex
	callbackMu  sync.Mutex
	conn        *websocket.Conn
	closed      bool
	closeAsked  bool
	updatesDone bool
	err         error
	sendCh      chan []byte
	closeCh     chan struct{}
	closeOnce   sync.Once
	queuedBytes int
	transcript  liveTranscript

	startedCh chan struct{}
	doneCh    chan struct{}
	startOnce sync.Once
	doneOnce  sync.Once
}

func startLiveDictation(ctx context.Context, language string, sampleRate int, onUpdate func(string)) *liveDictation {
	if sampleRate <= 0 {
		sampleRate = audiocapture.PresetSpeech.SampleRate
	}
	liveCtx, cancel := context.WithCancel(ctx)
	l := &liveDictation{
		ctx:           liveCtx,
		parentCtx:     ctx,
		cancel:        cancel,
		dial:          dialLiveDictation,
		language:      language,
		sampleRate:    sampleRate,
		finishTimeout: liveDictationFinishTimeout,
		sessionID:     newUUID(),
		attemptID:     newUUID(),
		onUpdate:      onUpdate,
		sendCh:        make(chan []byte, liveDictationQueueFrames),
		closeCh:       make(chan struct{}),
		startedCh:     make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
	go l.run()
	return l
}

func (l *liveDictation) SessionID() string { return l.sessionID }

func (l *liveDictation) markStarted() { l.startOnce.Do(func() { close(l.startedCh) }) }
func (l *liveDictation) markDone()    { l.doneOnce.Do(func() { close(l.doneCh) }) }

func (l *liveDictation) sessionStartMessage() []byte {
	payload, _ := json.Marshal(liveSessionStart{
		Type:               "session.start",
		DictationSessionID: l.sessionID,
		AttemptID:          l.attemptID,
		Config: liveSessionConfig{
			Language:               l.language,
			InputAudioFormat:       "pcm16",
			SampleRateHz:           l.sampleRate,
			NumChannels:            1,
			MaxBufferSizeBytes:     4194304,
			MaxUtteranceDurationMs: 30000,
			SessionTTLMs:           300000,
			ProviderMode:           "streaming_sse",
			TranscriptDeliveryMode: "segment",
			VAD: liveVADConfig{
				Type:              "server_vad",
				Threshold:         0.5,
				PrefixPaddingMs:   300,
				SilenceDurationMs: 500,
			},
		},
	})
	return payload
}

func encodeAudioAppend(samples []float32) []byte {
	pcm := make([]byte, len(samples)*2)
	audiocapture.Float32ToPCM16(pcm, samples)
	payload, _ := json.Marshal(clientAudioAppend{
		Type:  "audio.append",
		Audio: base64.StdEncoding.EncodeToString(pcm),
	})
	return payload
}

func (l *liveDictation) writeMessage(conn *websocket.Conn, msg []byte) error {
	_ = conn.SetWriteDeadline(time.Now().Add(liveDictationWriteTimeout))
	return conn.WriteMessage(websocket.TextMessage, msg)
}

func (l *liveDictation) run() {
	dialCtx, cancelDial := context.WithTimeout(l.ctx, liveDictationConnectTimeout)
	conn, err := l.dial(dialCtx)
	cancelDial()
	if err != nil {
		l.fail(err)
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = conn.Close()
		l.markStarted()
		l.markDone()
		return
	}
	l.conn = conn
	l.mu.Unlock()

	// Closing the connection on context cancellation unblocks both the
	// reader and a writer stuck in WriteMessage.
	go func() {
		<-l.ctx.Done()
		_ = conn.Close()
	}()

	go l.writeLoop(conn)
	l.readLoop(conn)
}

// writeLoop is the only goroutine that writes to the connection. It sends
// session.start first, then drains queued audio frames once the server has
// acknowledged the session, and finally session.close when asked.
func (l *liveDictation) writeLoop(conn *websocket.Conn) {
	if err := l.writeMessage(conn, l.sessionStartMessage()); err != nil {
		l.fail(err)
		return
	}

	select {
	case <-l.startedCh:
	case <-l.ctx.Done():
		return
	}

	for {
		l.mu.Lock()
		terminal := l.closed || l.err != nil
		l.mu.Unlock()
		if terminal || l.ctx.Err() != nil {
			return
		}
		select {
		case msg := <-l.sendCh:
			if err := l.writeMessage(conn, msg); err != nil {
				l.fail(err)
				return
			}
			l.noteWritten(len(msg))
		case <-l.closeCh:
			// closeAsked was set before closeCh closed, so no new frames
			// can arrive; drain what is queued, then close the session.
			for {
				select {
				case msg := <-l.sendCh:
					if err := l.writeMessage(conn, msg); err != nil {
						l.fail(err)
						return
					}
					l.noteWritten(len(msg))
				default:
					if err := l.writeMessage(conn, []byte(`{"type":"session.close"}`)); err != nil {
						l.fail(err)
					}
					return
				}
			}
		case <-l.ctx.Done():
			return
		}
	}
}

func (l *liveDictation) noteWritten(n int) {
	l.mu.Lock()
	l.queuedBytes -= n
	if l.queuedBytes < 0 {
		l.queuedBytes = 0
	}
	l.mu.Unlock()
}

func (l *liveDictation) drainSendQueue() {
	for {
		select {
		case <-l.sendCh:
		default:
			return
		}
	}
}

func (l *liveDictation) stopUpdates() {
	l.callbackMu.Lock()
	l.mu.Lock()
	l.updatesDone = true
	l.mu.Unlock()
	l.callbackMu.Unlock()
}

func (l *liveDictation) fail(err error) {
	if err == nil {
		err = errors.New("转写失败，请重试")
	}
	l.callbackMu.Lock()
	l.mu.Lock()
	if l.err == nil {
		l.err = err
	}
	l.updatesDone = true
	l.closed = true
	l.queuedBytes = 0
	conn := l.conn
	l.conn = nil
	l.mu.Unlock()
	l.callbackMu.Unlock()
	l.drainSendQueue()
	if conn != nil {
		_ = conn.Close()
	}
	l.cancel()
	l.markStarted()
	l.markDone()
}

// Close aborts the session and releases its connection and goroutines.
func (l *liveDictation) Close() {
	l.callbackMu.Lock()
	l.mu.Lock()
	l.closed = true
	l.updatesDone = true
	l.queuedBytes = 0
	conn := l.conn
	l.conn = nil
	l.mu.Unlock()
	l.callbackMu.Unlock()
	l.drainSendQueue()
	if conn != nil {
		_ = conn.Close()
	}
	l.cancel()
	l.markStarted()
	l.markDone()
}

// Append queues more mono float32 samples for streaming. It never blocks on
// the network: frames are handed to the writer goroutine through a bounded
// queue (see liveDictationMaxPendingData).
func (l *liveDictation) Append(samples []float32) {
	if len(samples) == 0 {
		return
	}
	msg := encodeAudioAppend(samples)

	l.mu.Lock()
	if l.closed || l.err != nil || l.closeAsked {
		l.mu.Unlock()
		return
	}
	if l.queuedBytes+len(msg) > liveDictationMaxPendingData {
		l.mu.Unlock()
		l.fail(errors.New("实时转写缓冲已满，请重试"))
		return
	}
	// Non-blocking enqueue while holding mu: Finish cannot set closeAsked
	// between the check above and the send, so frames never arrive after
	// the writer has drained the queue for session.close.
	select {
	case l.sendCh <- msg:
		l.queuedBytes += len(msg)
		l.mu.Unlock()
	default:
		l.mu.Unlock()
		l.fail(errors.New("实时转写缓冲已满，请重试"))
	}
}

func (l *liveDictation) readLoop(conn *websocket.Conn) {
	defer func() {
		l.stopUpdates()
		l.mu.Lock()
		l.queuedBytes = 0
		closed := l.closed
		hasErr := l.err != nil
		canceled := l.ctx.Err() != nil
		l.mu.Unlock()
		l.drainSendQueue()
		if !closed && !hasErr && !canceled {
			l.fail(errors.New("转写连接已断开，请重试"))
			return
		}
		l.markStarted()
		l.markDone()
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var ev dictationServerEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			l.fail(fmt.Errorf("转写响应解析失败：%w", err))
			return
		}
		switch ev.Type {
		case "session.started":
			l.markStarted()
		case "session.updated":
			if ev.Session != nil && ev.Session.Status == "closed" {
				l.mu.Lock()
				l.closed = true
				l.queuedBytes = 0
				l.mu.Unlock()
				l.drainSendQueue()
				l.markDone()
				return
			}
		case "transcript.segment", "transcript.final":
			// Gate previews with callbackMu so no callback can still be
			// in flight after Finish (or fail/Close) has returned.
			l.callbackMu.Lock()
			l.mu.Lock()
			if l.updatesDone {
				l.mu.Unlock()
				l.callbackMu.Unlock()
				continue
			}
			changed := l.transcript.apply(ev)
			text := l.transcript.text(true)
			l.mu.Unlock()
			if changed && l.onUpdate != nil {
				l.onUpdate(text)
			}
			l.callbackMu.Unlock()
		case "transcript.failed":
			l.fail(dictationError(ev.Error, "转写失败，请重试"))
			return
		case "session.error":
			if ev.Fatal {
				l.fail(dictationError(ev.Error, "转写失败，请重试"))
				return
			}
		}
	}
}

func dictationError(e *dictationEventError, fallback string) error {
	if e == nil || e.Message == "" {
		return errors.New(fallback)
	}
	return fmt.Errorf("转写失败：%s", truncateRunes(e.Message, 80))
}

// Finish ends the audio stream and waits for the server's final transcript.
// A single deadline bounds both waiting for session.started and waiting for
// the session to close, so Finish always returns in bounded time. On error
// the caller may fall back to uploading the complete recording.
func (l *liveDictation) Finish() (string, error) {
	defer l.Close()

	timer := time.NewTimer(l.finishTimeout)
	defer timer.Stop()

	parent := l.parentCtx
	if parent == nil {
		parent = l.ctx
	}

	select {
	case <-l.startedCh:
	case <-timer.C:
		l.fail(errLiveFinishTimeout)
		return "", errLiveFinishTimeout
	case <-parent.Done():
		return "", parent.Err()
	}
	if parent.Err() != nil {
		return "", parent.Err()
	}

	l.mu.Lock()
	err := l.err
	askClose := err == nil && !l.closed && !l.closeAsked
	if askClose {
		l.closeAsked = true
	}
	l.mu.Unlock()
	if askClose {
		l.closeOnce.Do(func() { close(l.closeCh) })
	}
	if err != nil {
		return "", err
	}

	select {
	case <-l.doneCh:
	case <-timer.C:
		l.fail(errLiveFinishTimeout)
		l.mu.Lock()
		err = l.err
		l.mu.Unlock()
		if err == nil {
			err = errLiveFinishTimeout
		}
		return "", err
	case <-parent.Done():
		return "", parent.Err()
	}
	if parent.Err() != nil {
		return "", parent.Err()
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return "", l.err
	}
	if l.transcript.hasUnfinalized() {
		return "", errors.New("转写未完成，请重试")
	}
	return l.transcript.text(false), nil
}
