package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPickAutoRefineModel(t *testing.T) {
	models := []codexModel{
		{Slug: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"},
		{Slug: "gpt-6.2-sol", DisplayName: "GPT-6.2-Sol"},
		{Slug: "gpt-6-luna", DisplayName: "GPT-6-Luna"},
		{Slug: "gpt-5.6-luna", DisplayName: "GPT-5.6-Luna"},
	}
	if got := pickAutoRefineModel(models); got.Slug != "gpt-6-luna" {
		t.Fatalf("got %+v, want gpt-6-luna", got)
	}

	miniOnly := []codexModel{
		{Slug: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"},
		{Slug: "gpt-5.4-mini", DisplayName: "GPT-5.4-Mini"},
	}
	if got := pickAutoRefineModel(miniOnly); got.Slug != "gpt-5.4-mini" {
		t.Fatalf("got %+v, want gpt-5.4-mini", got)
	}

	if got := pickAutoRefineModel(nil); got.Slug != defaultRefineModel {
		t.Fatalf("empty catalog picked %+v, want %s", got, defaultRefineModel)
	}
}

func TestParseResponsesSSE(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created"}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"{\"text\":\"hello"}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":" world\"}"}`,
		``,
		`event: response.output_text.done`,
		`data: {"type":"response.output_text.done","text":"{\"text\":\"hello world\"}"}`,
		``,
	}, "\n")

	got, err := parseResponsesSSE(strings.NewReader(sse))
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"text":"hello world"}` {
		t.Fatalf("got %q", got)
	}

	// Delta-only fallback when done event is absent.
	deltaOnly := `data: {"type":"response.output_text.delta","delta":"{\"text\":\"hi\"}"}` + "\n"
	got, err = parseResponsesSSE(strings.NewReader(deltaOnly))
	if err != nil || got != `{"text":"hi"}` {
		t.Fatalf("delta-only got %q, %v", got, err)
	}

	// Failed event surfaces error.
	failed := `data: {"type":"response.failed","response":{"error":{"message":"rate limited"}}}` + "\n"
	if _, err := parseResponsesSSE(strings.NewReader(failed)); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("expected rate limited error, got %v", err)
	}
}

func TestParseRefinedOutput(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"normal", `{"text":"帮我查一下竞态条件"}`, "帮我查一下竞态条件", false},
		{"empty_noise", `{"text":""}`, "", false},
		{"fenced", "```json\n{\"text\":\"GPTVoice\"}\n```", "GPTVoice", false},
		{"missing_field", `{}`, "", true},
		{"invalid_json", `plain text`, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseRefinedOutput(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tc.in, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("parseRefinedOutput(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
			}
		})
	}
}

func TestRefineTranscriptRequestAndGuards(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"tokens":{"access_token":"tok","account_id":"acc-1"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	old := transcribeClient
	defer func() { transcribeClient = old }()

	var gotPayload map[string]any
	transcribeClient = &http.Client{Transport: mockUpload(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != codexResponsesURL {
			t.Errorf("unexpected URL %s", req.URL)
		}
		if req.Header.Get("ChatGPT-Account-ID") != "acc-1" {
			t.Errorf("missing account header")
		}
		b, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(b, &gotPayload)
		sse := `data: {"type":"response.output_text.done","text":"{\"text\":\"优化后的文本\"}"}` + "\n"
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})}

	got, err := refineTranscript(t.Context(), "嗯那个优化后的文本", "zh", "gpt-6-luna", "GPTVoice, MyGo")
	if err != nil {
		t.Fatal(err)
	}
	if got != "优化后的文本" {
		t.Fatalf("got %q, want 优化后的文本", got)
	}
	if gotPayload["model"] != "gpt-6-luna" || gotPayload["stream"] != true || gotPayload["store"] != false {
		t.Errorf("unexpected payload: %+v", gotPayload)
	}
	instr, _ := gotPayload["instructions"].(string)
	if !strings.Contains(instr, "GPTVoice, MyGo") || !strings.Contains(instr, "Simplified Chinese") {
		t.Errorf("instructions missing glossary or language hint: %q", instr)
	}

	// Expansion guard: reject hallucinated long answers.
	transcribeClient = &http.Client{Transport: mockUpload(func(req *http.Request) (*http.Response, error) {
		longAnswer := strings.Repeat("The capital of France is Paris. ", 10)
		payload, _ := json.Marshal(map[string]string{"text": longAnswer})
		ev, _ := json.Marshal(map[string]string{"type": "response.output_text.done", "text": string(payload)})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: " + string(ev) + "\n"))}, nil
	})}
	if _, err := refineTranscript(t.Context(), "Paris?", "en", "gpt-6-luna", ""); err == nil {
		t.Fatalf("expected expansion guard error")
	}
}

func TestRefineWithRetryRefreshesModelCatalog(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"tokens":{"access_token":"tok"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	old := transcribeClient
	defer func() { transcribeClient = old }()

	var attempts []string
	transcribeClient = &http.Client{Transport: mockUpload(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/codex/models") {
			body := `{"models":[{"slug":"gpt-7-luna","display_name":"GPT-7-Luna","visibility":"list"}]}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		var payload struct {
			Model string `json:"model"`
		}
		b, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(b, &payload)
		attempts = append(attempts, payload.Model)
		if payload.Model == defaultRefineModel {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{"detail":"model not found"}`))}, nil
		}
		sse := `data: {"type":"response.output_text.done","text":"{\"text\":\"cleaned\"}"}` + "\n"
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})}

	a := newApp()
	got, err := a.refineWithRetry(t.Context(), "raw text", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != "cleaned" {
		t.Fatalf("got %q, want cleaned", got)
	}
	if len(attempts) != 2 || attempts[0] != defaultRefineModel || attempts[1] != "gpt-7-luna" {
		t.Fatalf("attempts = %v, want [%s gpt-7-luna]", attempts, defaultRefineModel)
	}
}

func TestJSONTextStreamExtractor(t *testing.T) {
	var ex jsonTextStreamExtractor
	deltas := []string{
		"```json\n{\"te",
		"xt\" : \"你好，",
		"\\\"GPT\\nVoice\\\" ",
		"\\uD83D",
		"\\uDE00",
		"\"}\n```",
	}
	var partials []string
	for _, d := range deltas {
		if p, ok := ex.Feed(d); ok {
			partials = append(partials, p)
		}
	}
	want := "你好，\"GPT\nVoice\" 😀"
	if len(partials) < 3 {
		t.Fatalf("expected multiple incremental partials, got %q", partials)
	}
	if partials[len(partials)-1] != want {
		t.Fatalf("final partial = %q, want %q", partials[len(partials)-1], want)
	}
}

func TestRefineTranscriptStreamEmitsPartials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"tokens":{"access_token":"tok"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	old := transcribeClient
	defer func() { transcribeClient = old }()

	sse := strings.Join([]string{
		`data: {"type":"response.output_text.delta","delta":"{\"text\":\"优化"}`,
		`data: {"type":"response.output_text.delta","delta":"后的"}`,
		`data: {"type":"response.output_text.delta","delta":"结果\"}"}`,
		`data: {"type":"response.output_text.done","text":"{\"text\":\"优化后的结果\"}"}`,
	}, "\n") + "\n"

	transcribeClient = &http.Client{Transport: mockUpload(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})}

	var partials []string
	got, err := refineTranscriptStream(t.Context(), "嗯优化后的结果", "zh", "gpt-6-luna", "", func(p string) {
		partials = append(partials, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "优化后的结果" {
		t.Fatalf("got %q, want 优化后的结果", got)
	}
	if len(partials) != 3 || partials[0] != "优化" || partials[1] != "优化后的" || partials[2] != "优化后的结果" {
		t.Fatalf("partials = %q", partials)
	}
}
