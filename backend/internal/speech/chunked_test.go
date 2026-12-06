package speech

import (
	"fmt"
	"testing"
)

type frameCounter struct{ calls int }

func (f *frameCounter) Transcribe(pcm []int16) (string, error) {
	f.calls++
	return fmt.Sprintf("%d frames", len(pcm)/frame), nil
}

func TestChunked(t *testing.T) {
	// silence 100, speech 300, silence 100, speech 300, silence 100, speech 200 to the end (frames)
	var pcm []int16
	for i, n := range []int{100, 300, 100, 300, 100, 200} {
		v := int16(i % 2 * 1000)
		for range n * frame {
			pcm = append(pcm, v)
		}
	}
	vad := newSegmenter(func(f []float32) float32 {
		if f[0] != 0 {
			return 0.9
		}
		return 0
	}, nil)
	m := &frameCounter{}
	got, err := chunked(vad, m, pcm)
	if err != nil {
		t.Fatal(err)
	}
	// utterance = 15 pre-roll + speech + 22 trailing silence; the first two (337 frames each) share
	// one call, the third (15 + 200, cut by the end of the recording) would exceed 28 s and starts
	// a new one at frame 885 (28.3 s).
	want := "[00:02] 674 frames\n[00:28] 215 frames"
	if got != want || m.calls != 2 {
		t.Fatalf("got %q in %d calls, want %q in 2", got, m.calls, want)
	}
}
