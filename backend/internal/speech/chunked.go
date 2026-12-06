package speech

import (
	"fmt"
	"strings"
)

// Chunked transcribes a long recording: VAD keeps only speech, consecutive utterances are packed
// into calls of at most 28 s (under Whisper's 30 s window), and each call becomes one
// "[mm:ss] text" line stamped with its first utterance's offset. Whole-file whisper on a 6-min
// meeting took ~171 s and hallucinated on silence.
type Chunked struct {
	Model   interface{ Transcribe([]int16) (string, error) }
	VADPath string
}

func (c Chunked) Transcribe(pcm []int16) (string, error) {
	seg, err := NewSegmenter(c.VADPath)
	if err != nil {
		return "", err
	}
	defer seg.Close()
	return chunked(seg, c.Model, pcm)
}

// ponytail: one stamp per pack (up to 28 s apart); map whisper segment t0s back if finer stamps matter.
func chunked(seg *Segmenter, m interface{ Transcribe([]int16) (string, error) }, pcm []int16) (string, error) {
	var lines []string
	var pack []int16
	at := 0 // sample offset of the pack's first utterance
	flush := func() error {
		if len(pack) == 0 {
			return nil
		}
		text, err := m.Transcribe(pack)
		pack = nil
		if text = strings.TrimSpace(text); err == nil && text != "" {
			s := at / SampleRate
			lines = append(lines, fmt.Sprintf("[%02d:%02d] %s", s/60, s%60, text))
		}
		return err
	}
	add := func(u []int16, end int) error {
		if len(pack)+len(u) > maxFrames*frame {
			if err := flush(); err != nil {
				return err
			}
		}
		if len(pack) == 0 {
			at = end - len(u)
		}
		pack = append(pack, u...)
		return nil
	}
	for i := 0; i < len(pcm); i += frame {
		end := min(i+frame, len(pcm))
		for _, u := range seg.Feed(pcm[i:end]) {
			if err := add(u, end-len(seg.part)); err != nil {
				return "", err
			}
		}
	}
	if seg.buf != nil && seg.speech >= minSpeech { // speech running to the end of the recording
		if err := add(seg.buf, len(pcm)-len(seg.part)); err != nil {
			return "", err
		}
	}
	if err := flush(); err != nil {
		return "", err
	}
	return strings.Join(lines, "\n"), nil
}
