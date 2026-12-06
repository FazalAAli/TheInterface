// Package speech turns the device's 16 kHz mono int16 PCM stream into text:
// streaming Silero VAD segments utterances, whisper.cpp transcribes them.
package speech

const SampleRate = 16000

const (
	frame      = 512 // Silero frame, also the device's frame size
	speechP    = 0.5 // hysteresis: between silenceP and speechP counts as neither
	silenceP   = 0.35
	preroll    = 16                      // frames (~0.5 s) kept from before onset; 320 ms clipped "Hey"
	endSilence = 22                      // frames (~700 ms) of silence end an utterance
	minSpeech  = 8                       // frames (~250 ms) of speech, else dropped (clicks, typing)
	maxFrames  = 28 * SampleRate / frame // force-cut under Whisper's 30 s window
)

// Segmenter cuts a PCM stream into utterances. Not safe for concurrent use.
type Segmenter struct {
	vad     func(frame []float32) float32 // speech probability of one 512-sample frame
	close   func()
	part    []int16   // incomplete frame carried between Feed calls
	pre     [][]int16 // pre-roll frames while idle
	buf     []int16   // current utterance; nil while idle
	speech  int
	silence int
	f       [frame]float32
}

// NewSegmenter loads the Silero VAD onnx model.
func NewSegmenter(vadModelPath string) (*Segmenter, error) {
	v, err := newSilero(vadModelPath)
	if err != nil {
		return nil, err
	}
	return newSegmenter(v.prob, v.close), nil
}

func newSegmenter(vad func([]float32) float32, close func()) *Segmenter {
	return &Segmenter{vad: vad, close: close}
}

func (s *Segmenter) Close() {
	if s.close != nil {
		s.close()
	}
}

// Feed accepts any chunk length and returns finished utterances (pre-roll and
// trailing silence included).
func (s *Segmenter) Feed(pcm []int16) [][]int16 {
	var out [][]int16
	s.part = append(s.part, pcm...)
	for len(s.part) >= frame {
		fr := append([]int16(nil), s.part[:frame]...)
		s.part = s.part[frame:]
		if u := s.feedFrame(fr); u != nil {
			out = append(out, u)
		}
	}
	s.part = append([]int16(nil), s.part...) // don't pin the grown backing array
	return out
}

func (s *Segmenter) feedFrame(fr []int16) []int16 {
	for i, v := range fr {
		s.f[i] = float32(v) / 32768
	}
	p := s.vad(s.f[:])
	if s.buf == nil {
		s.pre = append(s.pre, fr)
		if len(s.pre) > preroll {
			s.pre = s.pre[1:]
		}
		if p >= speechP {
			s.buf = make([]int16, 0, len(s.pre)*frame)
			for _, f := range s.pre {
				s.buf = append(s.buf, f...)
			}
			s.pre, s.speech, s.silence = nil, 1, 0
		}
		return nil
	}
	s.buf = append(s.buf, fr...)
	if p >= speechP {
		s.speech, s.silence = s.speech+1, 0
	} else if p < silenceP {
		s.silence++
	}
	if s.silence < endSilence && len(s.buf)/frame < maxFrames {
		return nil
	}
	u, keep := s.buf, s.speech >= minSpeech
	s.buf = nil
	if !keep {
		return nil
	}
	return u
}
