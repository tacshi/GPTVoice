package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func liveEvent(typ, utterance string, revision int, text string) dictationServerEvent {
	return dictationServerEvent{Type: typ, UtteranceID: utterance, Revision: revision, Text: text}
}

func TestLiveTranscriptRevisionsOrderingAndFinals(t *testing.T) {
	var tr liveTranscript
	if !tr.apply(liveEvent("transcript.segment", "u1", 1, " Hello")) {
		t.Fatal("first segment should update transcript")
	}
	if got := tr.text(true); got != "Hello" {
		t.Fatalf("preview = %q, want %q", got, "Hello")
	}
	if tr.apply(liveEvent("transcript.segment", "u1", 0, " stale")) {
		t.Fatal("stale revision should be ignored")
	}
	if got := tr.text(true); got != "Hello" {
		t.Fatalf("preview after stale segment = %q", got)
	}
	if !tr.apply(liveEvent("transcript.segment", "u2", 1, " world")) {
		t.Fatal("second utterance segment should update transcript")
	}
	if got := tr.text(true); got != "Hello world" {
		t.Fatalf("multi-utterance preview = %q, want %q", got, "Hello world")
	}
	if got := tr.text(false); got != "" {
		t.Fatalf("final-only text before finals = %q, want empty", got)
	}
	if !tr.hasUnfinalized() {
		t.Fatal("partial utterances should be reported as unfinalized")
	}
	if !tr.apply(liveEvent("transcript.final", "u1", 2, " Hello.")) {
		t.Fatal("final should update transcript")
	}
	if tr.apply(liveEvent("transcript.segment", "u1", 3, " ignored")) {
		t.Fatal("segment after final should be ignored")
	}
	if !tr.apply(liveEvent("transcript.final", "u2", 2, " world.")) {
		t.Fatal("second final should update transcript")
	}
	if got := tr.text(false); got != "Hello. world." {
		t.Fatalf("final text = %q, want %q", got, "Hello. world.")
	}
	if tr.hasUnfinalized() {
		t.Fatal("all utterances finalized")
	}

	var zh liveTranscript
	zh.apply(liveEvent("transcript.segment", "z1", 1, " 你好，"))
	zh.apply(liveEvent("transcript.final", "z1", 2, "你好，"))
	zh.apply(liveEvent("transcript.segment", "z2", 1, "世界"))
	if got := zh.text(true); got != "你好，世界" {
		t.Fatalf("Chinese preview = %q, want %q", got, "你好，世界")
	}
}

func TestEncodeAudioAppendPCM16(t *testing.T) {
	samples := []float32{0, 0.5, -0.5, 1}
	payload := encodeAudioAppend(samples)
	var msg clientAudioAppend
	if err := json.Unmarshal(payload, &msg); err != nil {
		t.Fatalf("unmarshal audio append: %v", err)
	}
	if msg.Type != "audio.append" {
		t.Fatalf("type = %q, want audio.append", msg.Type)
	}
	pcm, err := base64.StdEncoding.DecodeString(msg.Audio)
	if err != nil {
		t.Fatalf("decode audio: %v", err)
	}
	if len(pcm) != len(samples)*2 {
		t.Fatalf("pcm bytes = %d, want %d", len(pcm), len(samples)*2)
	}
	if pcm[0] != 0 || pcm[1] != 0 {
		t.Fatalf("zero sample encoded as %v", pcm[:2])
	}
	if pcm[2] == 0 && pcm[3] == 0 {
		t.Fatalf("0.5 sample encoded as zero")
	}
}

func pointLiveDialAt(t *testing.T, serverURL string) func() {
	t.Helper()
	prev := dialLiveDictation
	dialLiveDictation = func(ctx context.Context) (*websocket.Conn, error) {
		dialer := websocket.Dialer{
			Subprotocols:     []string{"chatgpt-dictation", "codex-desktop"},
			HandshakeTimeout: 5 * time.Second,
		}
		conn, _, err := dialer.DialContext(ctx, "ws"+strings.TrimPrefix(serverURL, "http"), nil)
		return conn, err
	}
	return func() { dialLiveDictation = prev }
}

func TestLiveDictationStreamsPreviewAndFinal(t *testing.T) {
	upgrader := websocket.Upgrader{Subprotocols: []string{"chatgpt-dictation"}}
	startCh := make(chan liveSessionStart, 1)
	releaseStarted := make(chan struct{})
	resultCh := make(chan error, 1)
	var mu sync.Mutex
	var receivedPCM int
	var sawClose bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			resultCh <- err
			return
		}
		defer func() { _ = conn.Close() }()

		var start liveSessionStart
		if err := conn.ReadJSON(&start); err != nil {
			resultCh <- err
			return
		}
		startCh <- start
		<-releaseStarted
		if err := conn.WriteJSON(map[string]any{
			"type": "session.started", "sequence_no": 1,
			"session": map[string]any{"session_id": "dict_test", "status": "active"},
		}); err != nil {
			resultCh <- err
			return
		}

		for {
			var msg struct {
				Type  string `json:"type"`
				Audio string `json:"audio"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				resultCh <- err
				return
			}
			switch msg.Type {
			case "audio.append":
				pcm, err := base64.StdEncoding.DecodeString(msg.Audio)
				if err != nil {
					resultCh <- err
					return
				}
				mu.Lock()
				first := receivedPCM == 0
				receivedPCM += len(pcm)
				mu.Unlock()
				if first {
					if err := conn.WriteJSON(map[string]any{
						"type": "transcript.segment", "sequence_no": 2,
						"utterance_id": "utt_1", "revision": 1, "text": " Hello",
					}); err != nil {
						resultCh <- err
						return
					}
				}
			case "session.close":
				mu.Lock()
				sawClose = true
				mu.Unlock()
				for _, ev := range []map[string]any{
					{"type": "transcript.segment", "sequence_no": 3, "utterance_id": "utt_1", "revision": 2, "text": " Hello, world"},
					{"type": "transcript.final", "sequence_no": 4, "utterance_id": "utt_1", "revision": 3, "text": "Hello, world"},
					{"type": "session.updated", "sequence_no": 5, "session": map[string]any{"session_id": "dict_test", "status": "closed"}},
				} {
					if err := conn.WriteJSON(ev); err != nil {
						resultCh <- err
						return
					}
				}
				resultCh <- nil
				return
			}
		}
	}))
	defer srv.Close()
	restore := pointLiveDialAt(t, srv.URL)
	defer restore()

	var previewsMu sync.Mutex
	var previews []string
	live := startLiveDictation(t.Context(), "en", 16000, func(text string) {
		previewsMu.Lock()
		previews = append(previews, text)
		previewsMu.Unlock()
	})

	var start liveSessionStart
	select {
	case start = <-startCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for session.start")
	}
	// Appending before session.started exercises the startup queue.
	live.Append([]float32{0.25, -0.25, 0.5, -0.5})
	close(releaseStarted)

	text, err := live.Finish()
	if err != nil {
		t.Fatalf("Finish() error: %v", err)
	}
	if text != "Hello, world" {
		t.Fatalf("Finish() = %q, want %q", text, "Hello, world")
	}
	if err := <-resultCh; err != nil {
		t.Fatalf("server error: %v", err)
	}
	if start.Type != "session.start" || start.Config.SampleRateHz != 16000 || start.Config.ProviderMode != "streaming_sse" {
		t.Fatalf("unexpected session.start: %+v", start)
	}
	mu.Lock()
	gotPCM := receivedPCM
	gotClose := sawClose
	mu.Unlock()
	if gotPCM != 4*2 {
		t.Fatalf("server received %d PCM bytes, want 8", gotPCM)
	}
	if !gotClose {
		t.Fatal("server did not receive session.close")
	}
	previewsMu.Lock()
	gotPreviews := append([]string(nil), previews...)
	previewsMu.Unlock()
	if len(gotPreviews) == 0 || gotPreviews[0] != "Hello" {
		t.Fatalf("previews = %v, want first preview %q", gotPreviews, "Hello")
	}
	if last := gotPreviews[len(gotPreviews)-1]; last != "Hello, world" {
		t.Fatalf("last preview = %q, want %q", last, "Hello, world")
	}
}

func TestLiveDictationStartMessageConfig(t *testing.T) {
	upgrader := websocket.Upgrader{Subprotocols: []string{"chatgpt-dictation"}}
	startCh := make(chan liveSessionStart, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		var start liveSessionStart
		if err := conn.ReadJSON(&start); err != nil {
			return
		}
		startCh <- start
		_ = conn.WriteJSON(map[string]any{
			"type": "session.started", "sequence_no": 1,
			"session": map[string]any{"session_id": "dict_test", "status": "active"},
		})
		for {
			var msg struct {
				Type string `json:"type"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type == "session.close" {
				_ = conn.WriteJSON(map[string]any{
					"type": "session.updated", "sequence_no": 2,
					"session": map[string]any{"session_id": "dict_test", "status": "closed"},
				})
				return
			}
		}
	}))
	defer srv.Close()
	restore := pointLiveDialAt(t, srv.URL)
	defer restore()

	live := startLiveDictation(t.Context(), "zh", 16000, nil)
	text, err := live.Finish()
	if err != nil || text != "" {
		t.Fatalf("Finish() = %q, %v; want empty transcript", text, err)
	}
	select {
	case start := <-startCh:
		if start.Type != "session.start" {
			t.Fatalf("type = %q", start.Type)
		}
		if start.DictationSessionID == "" || start.AttemptID == "" {
			t.Fatal("missing session/attempt id")
		}
		cfg := start.Config
		if cfg.Language != "zh" || cfg.InputAudioFormat != "pcm16" || cfg.SampleRateHz != 16000 ||
			cfg.NumChannels != 1 || cfg.ProviderMode != "streaming_sse" ||
			cfg.TranscriptDeliveryMode != "segment" || cfg.VAD.Type != "server_vad" {
			t.Fatalf("unexpected config: %+v", cfg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for session.start")
	}
}

func TestLiveDictationReturnsErrors(t *testing.T) {
	t.Run("dial_error", func(t *testing.T) {
		prev := dialLiveDictation
		dialLiveDictation = func(context.Context) (*websocket.Conn, error) {
			return nil, errors.New("dial failed")
		}
		defer func() { dialLiveDictation = prev }()
		live := startLiveDictation(t.Context(), "", 16000, nil)
		if _, err := live.Finish(); err == nil || !strings.Contains(err.Error(), "dial failed") {
			t.Fatalf("Finish() error = %v, want dial failed", err)
		}
	})

	t.Run("transcript_failed", func(t *testing.T) {
		upgrader := websocket.Upgrader{Subprotocols: []string{"chatgpt-dictation"}}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			var start liveSessionStart
			if err := conn.ReadJSON(&start); err != nil {
				return
			}
			_ = conn.WriteJSON(map[string]any{
				"type": "session.started", "sequence_no": 1,
				"session": map[string]any{"session_id": "dict_test", "status": "active"},
			})
			var msg struct {
				Type string `json:"type"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type == "session.close" {
				_ = conn.WriteJSON(map[string]any{
					"type": "transcript.failed", "sequence_no": 2, "utterance_id": "utt_1",
					"error": map[string]any{"code": "upstream", "message": "boom", "retryable": false},
				})
			}
		}))
		defer srv.Close()
		restore := pointLiveDialAt(t, srv.URL)
		defer restore()

		live := startLiveDictation(t.Context(), "", 16000, nil)
		if _, err := live.Finish(); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("Finish() error = %v, want transcript failure", err)
		}
	})
}

func TestLiveTranscriptStaleSameTextRevisionAndEmptyPartial(t *testing.T) {
	var tr liveTranscript
	tr.apply(liveEvent("transcript.segment", "u1", 1, "Hello"))
	// Same text at a newer revision: no preview change, but the revision
	// must advance so a delayed revision 2 cannot regress the preview.
	if tr.apply(liveEvent("transcript.segment", "u1", 3, "Hello")) {
		t.Fatal("unchanged text should not report an update")
	}
	if tr.apply(liveEvent("transcript.segment", "u1", 2, "Goodbye")) {
		t.Fatal("delayed older revision should be ignored after same-text revision 3")
	}
	if got := tr.text(true); got != "Hello" {
		t.Fatalf("preview = %q, want %q", got, "Hello")
	}
	if !tr.apply(liveEvent("transcript.segment", "u1", 4, "Hello world")) {
		t.Fatal("newer different text should update")
	}
	if got := tr.text(true); got != "Hello world" {
		t.Fatalf("preview = %q, want %q", got, "Hello world")
	}

	// An empty partial (e.g. background noise) must not count as
	// unfinalized speech at Finish time.
	var empty liveTranscript
	empty.apply(liveEvent("transcript.segment", "n1", 1, "   "))
	if got := empty.text(true); got != "" {
		t.Fatalf("empty partial preview = %q, want empty", got)
	}
	if empty.hasUnfinalized() {
		t.Fatal("empty partial should not be unfinalized")
	}
	empty.apply(liveEvent("transcript.final", "n1", 2, ""))
	if empty.hasUnfinalized() {
		t.Fatal("empty final should not be unfinalized")
	}
}

func TestShouldFallbackAfterLiveError(t *testing.T) {
	authErr := &authLoadError{Err: errors.New("missing auth")}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"auth_load", authErr, false},
		{"wrapped_auth_load", fmt.Errorf("dial: %w", authErr), false},
		{"http_401", &httpStatusError{Status: http.StatusUnauthorized, Err: errors.New("401")}, false},
		{"http_403", &httpStatusError{Status: http.StatusForbidden, Err: errors.New("403")}, true},
		{"http_500", &httpStatusError{Status: http.StatusInternalServerError, Err: errors.New("500")}, true},
		{"generic", errors.New("connection reset"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldFallbackAfterLiveError(tc.err); got != tc.want {
				t.Fatalf("shouldFallbackAfterLiveError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// serveLiveConn upgrades a loopback WebSocket and runs fn with the server
// connection, returning a cleanup func that restores the dial override.
func serveLiveConn(t *testing.T, fn func(*websocket.Conn)) func() {
	t.Helper()
	upgrader := websocket.Upgrader{Subprotocols: []string{"chatgpt-dictation"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		fn(conn)
	}))
	restore := pointLiveDialAt(t, srv.URL)
	return func() {
		restore()
		srv.Close()
	}
}

func readLiveStart(conn *websocket.Conn) {
	var start liveSessionStart
	_ = conn.ReadJSON(&start)
}

func writeLiveStarted(conn *websocket.Conn) {
	_ = conn.WriteJSON(map[string]any{
		"type": "session.started", "sequence_no": 1,
		"session": map[string]any{"session_id": "dict_test", "status": "active"},
	})
}

func TestLiveDictationFinishTimeoutWithoutStarted(t *testing.T) {
	cleanup := serveLiveConn(t, func(conn *websocket.Conn) {
		readLiveStart(conn)
		// Stall forever: never send session.started.
		_, _, _ = conn.ReadMessage()
	})
	defer cleanup()

	live := startLiveDictation(t.Context(), "", 16000, nil)
	live.finishTimeout = 300 * time.Millisecond

	// Append must never block the recording goroutine on this stall.
	samples := make([]float32, 1024)
	appendStart := time.Now()
	for i := 0; i < 50; i++ {
		live.Append(samples)
	}
	if d := time.Since(appendStart); d > time.Second {
		t.Fatalf("Append blocked for %v on a stalled connection", d)
	}

	start := time.Now()
	_, err := live.Finish()
	if !errors.Is(err, errLiveFinishTimeout) {
		t.Fatalf("Finish() error = %v, want finish timeout", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Finish() took %v waiting for session.started", d)
	}
}

func TestLiveDictationFinishTimeoutWaitingForClose(t *testing.T) {
	cleanup := serveLiveConn(t, func(conn *websocket.Conn) {
		readLiveStart(conn)
		writeLiveStarted(conn)
		for {
			var msg struct {
				Type string `json:"type"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type == "session.close" {
				// Never send session.updated(closed).
				_, _, _ = conn.ReadMessage()
				return
			}
		}
	})
	defer cleanup()

	live := startLiveDictation(t.Context(), "", 16000, nil)
	live.finishTimeout = 500 * time.Millisecond

	start := time.Now()
	_, err := live.Finish()
	if !errors.Is(err, errLiveFinishTimeout) {
		t.Fatalf("Finish() error = %v, want finish timeout", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Finish() took %v waiting for session close", d)
	}
}

func TestLiveDictationSessionErrorFatalVsNonFatal(t *testing.T) {
	t.Run("fatal", func(t *testing.T) {
		cleanup := serveLiveConn(t, func(conn *websocket.Conn) {
			readLiveStart(conn)
			writeLiveStarted(conn)
			_ = conn.WriteJSON(map[string]any{
				"type": "session.error", "sequence_no": 2, "fatal": true,
				"error": map[string]any{"code": "auth", "message": "fatal boom", "retryable": false},
			})
			_, _, _ = conn.ReadMessage()
		})
		defer cleanup()

		live := startLiveDictation(t.Context(), "", 16000, nil)
		live.finishTimeout = 3 * time.Second
		if _, err := live.Finish(); err == nil || !strings.Contains(err.Error(), "fatal boom") {
			t.Fatalf("Finish() error = %v, want fatal session error", err)
		}
	})

	t.Run("nonfatal_ignored", func(t *testing.T) {
		cleanup := serveLiveConn(t, func(conn *websocket.Conn) {
			readLiveStart(conn)
			writeLiveStarted(conn)
			_ = conn.WriteJSON(map[string]any{
				"type": "session.error", "sequence_no": 2, "fatal": false,
				"error": map[string]any{"code": "transient", "message": "transient warning", "retryable": true},
			})
			for {
				var msg struct {
					Type string `json:"type"`
				}
				if err := conn.ReadJSON(&msg); err != nil {
					return
				}
				if msg.Type == "session.close" {
					_ = conn.WriteJSON(map[string]any{
						"type": "transcript.final", "sequence_no": 3,
						"utterance_id": "utt_1", "revision": 1, "text": "ok done",
					})
					_ = conn.WriteJSON(map[string]any{
						"type": "session.updated", "sequence_no": 4,
						"session": map[string]any{"session_id": "dict_test", "status": "closed"},
					})
					return
				}
			}
		})
		defer cleanup()

		live := startLiveDictation(t.Context(), "", 16000, nil)
		live.finishTimeout = 3 * time.Second
		text, err := live.Finish()
		if err != nil || text != "ok done" {
			t.Fatalf("Finish() = %q, %v; want %q, nil", text, err, "ok done")
		}
	})
}

func TestLiveDictationUnexpectedDisconnect(t *testing.T) {
	cleanup := serveLiveConn(t, func(conn *websocket.Conn) {
		readLiveStart(conn)
		writeLiveStarted(conn)
		// Return: deferred close drops the connection mid-recording.
	})
	defer cleanup()

	live := startLiveDictation(t.Context(), "", 16000, nil)
	live.finishTimeout = 3 * time.Second
	// Give the reader goroutine time to observe the disconnect and record
	// the error before Finish runs.
	time.Sleep(150 * time.Millisecond)

	if _, err := live.Finish(); err == nil || !strings.Contains(err.Error(), "断开") {
		t.Fatalf("Finish() error = %v, want disconnect error", err)
	}
}

func TestLiveDictationUnfinalizedOnClose(t *testing.T) {
	cleanup := serveLiveConn(t, func(conn *websocket.Conn) {
		readLiveStart(conn)
		writeLiveStarted(conn)
		_ = conn.WriteJSON(map[string]any{
			"type": "transcript.segment", "sequence_no": 2,
			"utterance_id": "utt_1", "revision": 1, "text": "partial words",
		})
		for {
			var msg struct {
				Type string `json:"type"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type == "session.close" {
				// Close with a non-empty partial but no final.
				_ = conn.WriteJSON(map[string]any{
					"type": "session.updated", "sequence_no": 3,
					"session": map[string]any{"session_id": "dict_test", "status": "closed"},
				})
				return
			}
		}
	})
	defer cleanup()

	live := startLiveDictation(t.Context(), "", 16000, nil)
	live.finishTimeout = 3 * time.Second
	if _, err := live.Finish(); err == nil || !strings.Contains(err.Error(), "未完成") {
		t.Fatalf("Finish() error = %v, want unfinalized error", err)
	}
}

func TestLiveDictationContextCancelDuringDial(t *testing.T) {
	prev := dialLiveDictation
	dialLiveDictation = func(ctx context.Context) (*websocket.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	defer func() { dialLiveDictation = prev }()

	ctx, cancel := context.WithCancel(t.Context())
	live := startLiveDictation(ctx, "", 16000, nil)
	cancel()

	if _, err := live.Finish(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Finish() error = %v, want context canceled", err)
	}
}

func TestLiveDictationAppendOverflowClearsQueue(t *testing.T) {
	live := &liveDictation{
		cancel:    func() {},
		sendCh:    make(chan []byte, 4),
		closeCh:   make(chan struct{}),
		startedCh: make(chan struct{}),
		doneCh:    make(chan struct{}),
	}

	// One frame larger than the 4 MiB pending cap must fail the session
	// and release the queued buffer.
	live.Append(make([]float32, 2_200_000))

	live.mu.Lock()
	err := live.err
	queuedBytes := live.queuedBytes
	live.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "缓冲已满") {
		t.Fatalf("error = %v, want pending overflow", err)
	}
	if queuedBytes != 0 || len(live.sendCh) != 0 {
		t.Fatalf("queue retained after failure: bytes=%d frames=%d", queuedBytes, len(live.sendCh))
	}
	// Appending after a terminal failure is a no-op, not a panic.
	live.Append([]float32{0.1})
}
