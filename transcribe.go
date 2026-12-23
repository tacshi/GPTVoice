package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// authFile mirrors the parts of ~/.codex/auth.json GPTVoice reads.
// It never writes the file: Codex owns refresh of these tokens.
type authFile struct {
	Tokens struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"tokens"`
}

type authLoadError struct {
	Err error
}

func (e *authLoadError) Error() string { return e.Err.Error() }
func (e *authLoadError) Unwrap() error { return e.Err }

func loadAuth() (authFile, error) {
	var a authFile
	home, err := os.UserHomeDir()
	if err != nil {
		return a, &authLoadError{Err: err}
	}
	dir, err := os.OpenRoot(filepath.Join(home, ".codex"))
	if err != nil {
		return a, &authLoadError{Err: errors.New("请先在 Codex 中登录 ChatGPT")}
	}
	defer func() { _ = dir.Close() }()
	data, err := dir.ReadFile("auth.json")
	if err != nil || json.Unmarshal(data, &a) != nil || a.Tokens.AccessToken == "" {
		return a, &authLoadError{Err: errors.New("请在 Codex 中重新登录 ChatGPT")}
	}
	return a, nil
}

func tokenExpiry(token string) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp == 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type transcribeResult struct {
	Text string `json:"text"`
}

var transcribeTransport = &http.Transport{
	Proxy: systemProxyFunc,
	DialContext: (&net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          10,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   15 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

var transcribeClient = &http.Client{
	Transport: transcribeTransport,
}

func applyCodexHeaders(req *http.Request, auth authFile) {
	req.Header.Set("Authorization", "Bearer "+auth.Tokens.AccessToken)
	if auth.Tokens.AccountID != "" {
		req.Header.Set("ChatGPT-Account-ID", auth.Tokens.AccountID)
	}
	req.Header.Set("originator", "Codex Desktop")
	req.Header.Set("OAI-Product-Sku", "CODEX")
	req.Header.Set("Origin", "https://chatgpt.com")
	req.Header.Set("Referer", "https://chatgpt.com/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.8154.113 Safari/537.36")
	req.Header.Set("sec-ch-ua", `"Chromium";v="159", "Google Chrome";v="159", "Not-A.Brand";v="8"`)
}

// transcribe POSTs a WAV file to the ChatGPT backend dictation endpoint,
// using the signed-in ChatGPT subscription token from ~/.codex/auth.json.
// The browser-like User-Agent is required: without it Cloudflare answers
// 403 error 1010 (verified in the spike).
func transcribe(ctx context.Context, file *os.File, language string, duration time.Duration) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	wavData, err := io.ReadAll(file)
	if err != nil {
		return "", err
	}
	return transcribeWAV(ctx, wavData, language, duration, newUUID())
}

// transcribeWAV POSTs in-memory WAV audio bytes to the ChatGPT backend
// dictation endpoint. Callers streaming multiple chunks of one utterance
// should share the same sessionID across chunks.
func transcribeWAV(ctx context.Context, wavData []byte, language string, duration time.Duration, sessionID string) (string, error) {
	auth, err := loadAuth()
	if err != nil {
		return "", err
	}
	if sessionID == "" {
		sessionID = newUUID()
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "codex.wav")
	if err != nil {
		return "", err
	}
	// CreateFormFile's default type is application/octet-stream; the
	// endpoint keys the decoder off the filename extension, which is
	// enough (verified with both .wav and .m4a).
	if _, err := fw.Write(wavData); err != nil {
		return "", err
	}
	fields := []struct{ k, v string }{
		{"dictation_session_id", sessionID},
		{"attempt_id", newUUID()},
		{"duration_ms", fmt.Sprintf("%d", duration.Milliseconds())},
	}
	if language != "" {
		fields = append(fields, struct{ k, v string }{"language", language})
	}
	for _, f := range fields {
		if err := mw.WriteField(f.k, f.v); err != nil {
			return "", err
		}
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	// Same timeout shape as the desktop app: 60s + 1ms per 100 bytes.
	timeout := 60*time.Second + time.Duration(len(wavData)/100)*time.Millisecond
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "https://chatgpt.com/backend-api/transcribe", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	applyCodexHeaders(req, auth)

	resp, err := transcribeClient.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return "", context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", fmt.Errorf("转写请求超时，请检查网络连接")
		}
		return "", fmt.Errorf("无法连接 ChatGPT，请检查网络后重试")
	}
	defer func() { _ = resp.Body.Close() }()

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return "", fmt.Errorf("读取转写响应失败：%w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return "", &httpStatusError{Status: resp.StatusCode, Err: formatHTTPError(resp.StatusCode, data)}
	}
	var out transcribeResult
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("转写响应解析失败：%w", err)
	}
	return out.Text, nil
}

type httpStatusError struct {
	Status int
	Err    error
}

func (e *httpStatusError) Error() string { return e.Err.Error() }
func (e *httpStatusError) Unwrap() error { return e.Err }

func formatHTTPError(status int, body []byte) error {
	switch status {
	case http.StatusUnauthorized:
		return fmt.Errorf("登录已过期（401），请在 Codex 中重新登录")
	case http.StatusTooManyRequests:
		return fmt.Errorf("请求过于频繁（429），请稍后再试")
	}

	detail := extractAPIErrorDetail(body)
	if status == http.StatusForbidden {
		if detail != "" {
			return fmt.Errorf("请求被拒绝（403）：%s", detail)
		}
		return fmt.Errorf("请求被拒绝（403），请检查代理或重新登录")
	}
	if detail != "" {
		return fmt.Errorf("转写失败（HTTP %d）：%s", status, detail)
	}
	return fmt.Errorf("转写失败（HTTP %d）", status)
}

func extractAPIErrorDetail(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" || strings.HasPrefix(trimmed, "<") {
		return ""
	}
	var payload struct {
		Detail any `json:"detail"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil {
		if payload.Error.Message != "" {
			return truncateRunes(payload.Error.Message, 80)
		}
		if s, ok := payload.Detail.(string); ok && s != "" {
			return truncateRunes(s, 80)
		}
	}
	return truncateRunes(trimmed, 80)
}
