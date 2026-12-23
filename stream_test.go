package main

import (
	"encoding/binary"
	"testing"
	"time"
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
