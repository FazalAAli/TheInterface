package ingest

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"backend/internal/ingest/ingesttest"
)

func frame(typ byte, payload []byte) []byte {
	return append(binary.LittleEndian.AppendUint16([]byte{typ}, uint16(len(payload))), payload...)
}

var audio = frame(tAudio, []byte(strings.Repeat("\x01\x00", FrameSamples)))

// recorder Handler: logs each call as a string.
type rec struct {
	mu    sync.Mutex
	calls []string
	audio []int16
	block chan struct{} // if set, Audio waits on it
}

func (r *rec) add(s string) { r.mu.Lock(); r.calls = append(r.calls, s); r.mu.Unlock() }
func (r *rec) Audio(pcm []int16, wav string, off time.Duration) {
	if r.block != nil {
		<-r.block
	}
	r.mu.Lock()
	r.audio = append(r.audio, pcm...)
	r.mu.Unlock()
	r.add(fmt.Sprintf("audio %d %s %v", len(pcm), wav, off))
}
func (r *rec) Button(kind string)      { r.add("button " + kind) }
func (r *rec) Info(text string)        { r.add("info " + text) }
func (r *rec) Connected(remote string) { r.add("connected") }
func (r *rec) Disconnected()           { r.add("disconnected") }
func (r *rec) count(prefix string) (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

type panicky struct{}

func (panicky) Audio([]int16, string, time.Duration) { panic("audio") }
func (panicky) Button(string)                        { panic("button") }
func (panicky) Info(string)                          { panic("info") }
func (panicky) Connected(string)                     { panic("connected") }
func (panicky) Disconnected()                        { panic("disconnected") }

// start runs serve on a loopback port; returns its address and a stop func that waits for it.
func start(t *testing.T, dir string, h Handler) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- serve(ctx, ln, dir, h) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(stop)
	return ln.Addr().String(), stop
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func events(t *testing.T, dir string) []map[string]any {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	var out []map[string]any
	for line := range strings.Lines(string(b)) {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

func wavs(t *testing.T, dir string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, "*.wav"))
	slices.Sort(m)
	return m
}

func setVar[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// Framing, rotation, button event offset, Handler call sequence.
func TestFramingRotationEvents(t *testing.T) {
	setVar(t, &rotateSamples, FrameSamples) // rotate after one frame
	dir := t.TempDir()
	h := &rec{}
	addr, _ := start(t, dir, h)
	c := dial(t, addr)
	c.Write(slices.Concat(audio, frame(tButton, []byte{2}), audio, audio[:5])) // trailing partial frame
	c.Close()
	waitFor(t, "disconnect", func() bool { return h.count("disconnected") == 1 })

	ws := wavs(t, dir)
	if len(ws) != 2 {
		t.Fatalf("wavs: %v", ws)
	}
	for _, w := range ws {
		pcm, err := ingesttest.ReadWAV(w)
		if err != nil || len(pcm) != FrameSamples || pcm[0] != 1 {
			t.Fatalf("%s: %d samples, %v", w, len(pcm), err)
		}
	}
	w0, w1 := filepath.Base(ws[0]), filepath.Base(ws[1])
	ev := events(t, dir)
	if len(ev) != 3 || ev[0]["connect"] == nil || ev[0]["file"] != nil || ev[2]["disconnect"] != "eof" {
		t.Fatalf("events: %v", ev)
	}
	if b := ev[1]; b["button"] != "long" || b["offset_s"] != 0.032 || b["file"] != w0 {
		t.Fatalf("button event: %v", b)
	}
	want := []string{"connected", "audio 512 " + w0 + " 32ms", "button long", "audio 512 " + w1 + " 32ms", "disconnected"}
	if !slices.Equal(h.calls, want) {
		t.Fatalf("calls:\n%q\nwant\n%q", h.calls, want)
	}
}

// A link that goes quiet without FIN (board reset) is closed and its WAV finalized.
func TestIdleTimeout(t *testing.T) {
	setVar(t, &idleTimeout, 200*time.Millisecond)
	dir := t.TempDir()
	h := &rec{}
	addr, _ := start(t, dir, h)
	c := dial(t, addr)
	c.Write(slices.Concat(frame(tInfo, []byte("reset=POWERON")), audio)) // then silence, socket open
	waitFor(t, "disconnect", func() bool { return h.count("disconnected") == 1 })

	c.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("server did not close the socket: %v", err)
	}
	ev := events(t, dir)
	if ev[1]["info"] != "reset=POWERON" || ev[2]["disconnect"] != "idle timeout" {
		t.Fatalf("events: %v", ev)
	}
	if pcm, err := ingesttest.ReadWAV(wavs(t, dir)[0]); err != nil || len(pcm) != FrameSamples {
		t.Fatalf("wav: %d samples, %v", len(pcm), err)
	}
}

// Handler panics must not cost the archive, the connection, or the server.
func TestHandlerPanics(t *testing.T) {
	dir := t.TempDir()
	addr, _ := start(t, dir, panicky{})
	for range 2 { // second connection proves the server survived
		n := len(events(t, dir)) + 4 // connect, info, button, disconnect
		c := dial(t, addr)
		c.Write(slices.Concat(frame(tInfo, []byte("hi")), audio, frame(tButton, []byte{1}), audio))
		c.Close()
		waitFor(t, "events", func() bool { return len(events(t, dir)) == n })
	}
	for _, w := range wavs(t, dir) {
		if pcm, err := ingesttest.ReadWAV(w); err != nil || len(pcm) != 2*FrameSamples {
			t.Fatalf("%s: %d samples, %v", w, len(pcm), err)
		}
	}
}

// A stuck Handler neither blocks socket reads nor the archive; excess audio calls are dropped.
func TestSlowHandler(t *testing.T) {
	dir := t.TempDir()
	h := &rec{block: make(chan struct{})}
	addr, _ := start(t, dir, h)
	c := dial(t, addr)
	n := queueLen + 50
	c.Write(slices.Repeat(audio, n))
	c.Close()
	waitFor(t, "reader done", func() bool {
		ev := events(t, dir)
		return len(ev) > 0 && ev[len(ev)-1]["disconnect"] != nil
	})
	if pcm, _ := ingesttest.ReadWAV(wavs(t, dir)[0]); len(pcm) != n*FrameSamples {
		t.Fatalf("archive has %d samples, want %d", len(pcm), n*FrameSamples)
	}
	close(h.block)
	waitFor(t, "handler drain", func() bool { return h.count("disconnected") == 1 })
	if a := h.count("audio"); a >= n || a < queueLen-2 {
		t.Fatalf("audio calls %d of %d", a, n)
	}
}

// A new connection replaces the current one (stale link after a board reset).
func TestReplace(t *testing.T) {
	dir := t.TempDir()
	h := &rec{}
	addr, _ := start(t, dir, h)
	a := dial(t, addr)
	a.Write(audio)
	waitFor(t, "first audio", func() bool { return h.count("audio") == 1 })
	b := dial(t, addr)
	b.Write(audio)
	waitFor(t, "second audio", func() bool { return h.count("audio") == 2 })

	a.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := a.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("old connection not closed: %v", err)
	}
	h.mu.Lock()
	got := strings.Join(h.calls, ",")
	h.mu.Unlock()
	if !strings.HasPrefix(got, "connected,audio") || !strings.Contains(got, "disconnected,connected,audio") {
		t.Fatalf("calls: %s", got)
	}
	if ev := events(t, dir); ev[1]["disconnect"] != "replaced" || len(wavs(t, dir)) != 2 {
		t.Fatalf("events: %v", ev)
	}
}

// End to end: Feed (the fake device) -> Serve -> Handler and archive, in real time.
func TestLoopback(t *testing.T) {
	dir := t.TempDir()
	h := &rec{}
	addr, stop := start(t, dir, h)
	pcm := make([]int16, Rate) // 1 s: 31 whole frames + a partial one
	for i := range pcm {
		pcm[i] = int16(i)
	}
	t0 := time.Now()
	err := ingesttest.Feed(context.Background(), addr, pcm, []ingesttest.Press{{At: 5 * time.Second, Kind: "long"}, {At: 500 * time.Millisecond, Kind: "short"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if el := time.Since(t0); el < 900*time.Millisecond {
		t.Fatalf("not real time: %v", el)
	}
	waitFor(t, "disconnect", func() bool { return h.count("disconnected") == 1 })
	stop()

	sent := pcm[:31*FrameSamples]
	if !slices.Equal(h.audio, sent) {
		t.Fatalf("handler got %d samples, want %d", len(h.audio), len(sent))
	}
	if got, _ := ingesttest.ReadWAV(wavs(t, dir)[0]); !slices.Equal(got, sent) {
		t.Fatalf("archive has %d samples, want %d", len(got), len(sent))
	}
	ev := events(t, dir)
	if !strings.HasPrefix(ev[1]["info"].(string), "reset=") ||
		ev[2]["button"] != "short" || ev[2]["offset_s"] != 0.512 || // sent before the frame at 512 ms
		ev[3]["button"] != "long" || ev[3]["offset_s"] != 0.992 { // past the end: after the last frame
		t.Fatalf("events: %v", ev)
	}
	if h.calls[1] != "info "+ev[1]["info"].(string) || h.calls[18] != "button short" {
		t.Fatalf("calls: %q", h.calls[:20])
	}
}
