package speech

import (
	"fmt"
	"log"
	"os"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

// Silero VAD via onnxruntime, one 512-sample frame per call with the LSTM state
// and 64-sample context carried, i.e. true streaming. whisper.cpp's VAD API
// resets state on every call, so it can't stream.

var ortInit = sync.OnceValue(func() error {
	lib := os.Getenv("ONNXRUNTIME_LIB")
	if lib == "" {
		lib = "libonnxruntime.so"
	}
	ort.SetSharedLibraryPath(lib)
	return ort.InitializeEnvironment()
})

const vadCtx = 64

type silero struct {
	sess          *ort.AdvancedSession
	in, out       *ort.Tensor[float32]
	state, stateN *ort.Tensor[float32]
	sr            *ort.Scalar[int64]
}

func newSilero(path string) (*silero, error) {
	if err := ortInit(); err != nil {
		return nil, fmt.Errorf("onnxruntime init (set ONNXRUNTIME_LIB): %w", err)
	}
	v := &silero{}
	var err error
	if v.in, err = ort.NewEmptyTensor[float32](ort.NewShape(1, vadCtx+frame)); err != nil {
		return nil, err
	}
	v.out, _ = ort.NewEmptyTensor[float32](ort.NewShape(1, 1))
	v.state, _ = ort.NewEmptyTensor[float32](ort.NewShape(2, 1, 128))
	v.stateN, _ = ort.NewEmptyTensor[float32](ort.NewShape(2, 1, 128))
	v.sr, _ = ort.NewScalar[int64](SampleRate)
	opts, err := ort.NewSessionOptions()
	if err != nil {
		v.close()
		return nil, err
	}
	defer opts.Destroy()
	opts.SetIntraOpNumThreads(1) // tiny model; threads cost more than they save
	opts.SetInterOpNumThreads(1)
	v.sess, err = ort.NewAdvancedSession(path,
		[]string{"input", "state", "sr"}, []string{"output", "stateN"},
		[]ort.Value{v.in, v.state, v.sr}, []ort.Value{v.out, v.stateN}, opts)
	if err != nil {
		v.close()
		return nil, fmt.Errorf("load VAD %s: %w", path, err)
	}
	return v, nil
}

func (v *silero) prob(fr []float32) float32 {
	in := v.in.GetData()
	copy(in, in[frame:]) // previous frame's last 64 samples become context
	copy(in[vadCtx:], fr)
	if err := v.sess.Run(); err != nil {
		log.Printf("speech: VAD run: %v", err) // ponytail: treat as silence, the stream must keep going
		return 0
	}
	copy(v.state.GetData(), v.stateN.GetData())
	return v.out.GetData()[0]
}

func (v *silero) close() {
	if v.sess != nil {
		v.sess.Destroy()
	}
	for _, t := range []*ort.Tensor[float32]{v.in, v.out, v.state, v.stateN} {
		if t != nil {
			t.Destroy()
		}
	}
	if v.sr != nil {
		v.sr.Destroy()
	}
}
