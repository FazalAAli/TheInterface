package speech

/*
#cgo pkg-config: whisper
#include <stdlib.h>
#include <whisper.h>
#include <ggml-backend.h>
static void quiet(enum ggml_log_level l, const char *t, void *u) {}
// nixpkgs builds ggml with GGML_BACKEND_DL: CPU backends are plugins found via
// the compiled-in GGML_BACKEND_DIR, but only once something asks to load them.
static void whisper_setup(void) { whisper_log_set(quiet, NULL); ggml_backend_load_all(); }
*/
import "C"

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"unsafe"
)

func init() { C.whisper_setup() }

var lang = C.CString("en") // ponytail: never freed, lives for the process

// Model is a loaded whisper.cpp model. Transcribe is safe for concurrent use.
type Model struct {
	mu  sync.Mutex // ponytail: one whisper_full at a time per model; per-caller whisper_state if throughput matters
	ctx *C.struct_whisper_context
}

func LoadModel(path string) (*Model, error) {
	cp := C.CString(path)
	defer C.free(unsafe.Pointer(cp))
	p := C.whisper_context_default_params()
	p.use_gpu = false
	ctx := C.whisper_init_from_file_with_params(cp, p)
	if ctx == nil {
		return nil, errors.New("speech: failed to load whisper model " + path)
	}
	return &Model{ctx: ctx}, nil
}

// Transcribe returns the text of 16 kHz mono PCM. Segments whisper judges as
// non-speech (no_speech_prob > 0.6 and avg_logprob < -1.0, whisper.cpp's
// defaults, same as the Python filter) are dropped inside whisper_full.
func (m *Model) Transcribe(pcm []int16) (string, error) {
	if len(pcm) == 0 {
		return "", nil
	}
	f := make([]float32, len(pcm))
	for i, v := range pcm {
		f[i] = float32(v) / 32768
	}
	p := C.whisper_full_default_params(C.WHISPER_SAMPLING_BEAM_SEARCH)
	p.beam_search.beam_size = 5
	p.language = lang
	p.no_context = true // condition_on_previous_text=False
	p.n_threads = C.int(max(1, runtime.NumCPU()/2))
	p.print_progress, p.print_realtime, p.print_timestamps = false, false, false

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx == nil {
		return "", errors.New("speech: model closed")
	}
	if C.whisper_full(m.ctx, p, (*C.float)(&f[0]), C.int(len(f))) != 0 {
		return "", errors.New("speech: whisper_full failed")
	}
	var parts []string
	for i := range int(C.whisper_full_n_segments(m.ctx)) {
		if t := strings.TrimSpace(C.GoString(C.whisper_full_get_segment_text(m.ctx, C.int(i)))); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " "), nil
}

func (m *Model) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx != nil {
		C.whisper_free(m.ctx)
		m.ctx = nil
	}
}
