package speech

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Real models + real audio. Models come from `just models`; the WAV from
// SPEECH_TEST_WAV (any 16 kHz mono int16 recording). Skips when either is absent.
func TestIntegration(t *testing.T) {
	models := filepath.Join("..", "..", "models")
	wav := os.Getenv("SPEECH_TEST_WAV")
	vadPath, small := filepath.Join(models, "silero_vad.onnx"), filepath.Join(models, "ggml-small.en-q8_0.bin")
	for _, p := range []string{vadPath, small, wav} {
		if _, err := os.Stat(p); p == "" || err != nil {
			t.Skipf("missing %q (run `just models`, set SPEECH_TEST_WAV)", p)
		}
	}
	pcm := readWav(t, wav)
	t.Logf("audio %.1f s", float64(len(pcm))/SampleRate)

	seg, err := NewSegmenter(vadPath)
	if err != nil {
		t.Fatal(err)
	}
	defer seg.Close()
	start := time.Now()
	var utts [][]int16
	for i := 0; i < len(pcm); i += 512 {
		utts = append(utts, seg.Feed(pcm[i:min(i+512, len(pcm))])...)
	}
	t.Logf("VAD: %d utterances in %v", len(utts), time.Since(start))
	if len(utts) == 0 {
		t.Fatal("no utterances found")
	}

	m, err := LoadModel(small)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, u := range utts {
		start := time.Now()
		text, err := m.Transcribe(u)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("small.en %.1fs audio in %.2fs: %q", float64(len(u))/SampleRate, time.Since(start).Seconds(), text)
	}

	turbo := filepath.Join(models, "ggml-large-v3-turbo-q8_0.bin")
	if _, err := os.Stat(turbo); err != nil || testing.Short() {
		return
	}
	tm, err := LoadModel(turbo)
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close()
	// Meeting re-transcribe: VAD utterances, not the whole file. Whole-file
	// whisper on long silent stretches loops ("oh oh oh", "Thank you.") and is ~10x slower.
	start = time.Now()
	var texts []string
	for _, u := range utts {
		text, err := tm.Transcribe(u)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, text)
	}
	t.Logf("turbo %d utterances in %.2fs: %q", len(utts), time.Since(start).Seconds(), strings.Join(texts, " | "))
}

// readWav returns the samples of a 16 kHz mono int16 WAV.
func readWav(t *testing.T, path string) []int16 {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 12; i+8 <= len(b); {
		id, n := string(b[i:i+4]), int(binary.LittleEndian.Uint32(b[i+4:]))
		i += 8
		if id == "fmt " && (binary.LittleEndian.Uint16(b[i+2:]) != 1 || binary.LittleEndian.Uint32(b[i+4:]) != SampleRate) {
			t.Fatalf("%s: want 16 kHz mono", path)
		}
		if id == "data" {
			d := b[i:min(i+n, len(b))]
			pcm := make([]int16, len(d)/2)
			for j := range pcm {
				pcm[j] = int16(binary.LittleEndian.Uint16(d[2*j:]))
			}
			return pcm
		}
		i += n + n&1
	}
	t.Fatalf("%s: no data chunk", path)
	return nil
}
