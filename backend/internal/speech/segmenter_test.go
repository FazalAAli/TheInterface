package speech

import (
	"slices"
	"testing"
)

// run feeds the frames in odd-sized chunks through a fake VAD that returns
// probs[i] for frame i, and returns the utterance lengths in frames.
func run(t *testing.T, probs []float32) []int {
	t.Helper()
	i := 0
	s := newSegmenter(func([]float32) float32 { i++; return probs[i-1] }, nil)
	pcm := make([]int16, len(probs)*frame)
	var got []int
	for len(pcm) > 0 {
		n := min(len(pcm), 1000)
		for _, u := range s.Feed(pcm[:n]) {
			if len(u)%frame != 0 {
				t.Fatalf("utterance not frame-aligned: %d samples", len(u))
			}
			got = append(got, len(u)/frame)
		}
		pcm = pcm[n:]
	}
	return got
}

// seq(p, n, p, n, ...) repeats probability p n times.
func seq(parts ...any) []float32 {
	var out []float32
	for i := 0; i < len(parts); i += 2 {
		for range parts[i+1].(int) {
			out = append(out, float32(parts[i].(float64)))
		}
	}
	return out
}

func TestSegmenter(t *testing.T) {
	cases := []struct {
		name  string
		probs []float32
		want  []int
	}{
		// 15 pre-roll + onset + 9 speech + 22 silence
		{"utterance", seq(0.0, 30, 0.9, 10, 0.0, 30), []int{16 + 9 + 22}},
		{"too short dropped", seq(0.0, 30, 0.9, 7, 0.0, 30), nil},
		{"min speech kept", seq(0.0, 30, 0.9, 8, 0.0, 30), []int{16 + 7 + 22}},
		{"short pre-roll at stream start", seq(0.9, 10, 0.0, 22), []int{10 + 22}},
		// 0.4 is neither speech nor silence: doesn't reset or advance the silence count
		{"hysteresis", seq(0.0, 16, 0.9, 10, 0.0, 21, 0.4, 5, 0.0, 1), []int{16 + 9 + 21 + 5 + 1}},
		{"speech resets silence", seq(0.0, 16, 0.9, 10, 0.0, 21, 0.9, 1, 0.0, 21), nil},
		{"force cut", seq(0.9, maxFrames+20, 0.0, 22), []int{maxFrames, 20 + 22}},
		{"two utterances", seq(0.0, 20, 0.9, 10, 0.0, 22, 0.0, 3, 0.9, 8, 0.0, 22), []int{47, 3 + 1 + 7 + 22}},
	}
	for _, c := range cases {
		if got := run(t, c.probs); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestFeedKeepsSamples(t *testing.T) {
	s := newSegmenter(func(f []float32) float32 {
		if f[0] != 0 {
			return 0.9
		}
		return 0
	}, nil)
	var in []int16
	for i := range 40 * frame {
		v := int16(i%30000 + 1)
		if i >= 30*frame {
			v = 0
		}
		in = append(in, v)
	}
	var out [][]int16
	for i := 0; i < len(in); i += 333 {
		out = append(out, s.Feed(in[i:min(i+333, len(in))])...)
	}
	// 10 silent frames so far; 22 more end the utterance
	in2 := make([]int16, 22*frame)
	out = append(out, s.Feed(in2)...)
	if len(out) != 1 || !slices.Equal(out[0][:30*frame], in[:30*frame]) {
		t.Fatalf("utterance samples don't match input")
	}
}
