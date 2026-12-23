package main

import (
	"encoding/binary"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/plugins/audiocapture"
)

// streamVADMinSilence is passed explicitly to audiocapture.VADOptions so the
// input detector uses the exact hangover expected by the UI and recorder.
const streamVADMinSilence = 250 * time.Millisecond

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
