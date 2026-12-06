// Package ingest receives the desk mic's framed TCP stream, archives it as rotating WAV files plus
// an events.jsonl log, and forwards everything to a Handler.
//
// Frame: [type u8][len u16 LE][payload]; 1 = int16 PCM @16 kHz (512 samples), 2 = button
// (1 short / 2 long), 3 = info (ASCII status, sent on every connect).
package ingest

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	Rate         = 16000
	FrameSamples = 512 // 32 ms per audio frame

	tAudio, tButton, tInfo = 1, 2, 3
)

// Package vars so tests can shrink them.
var (
	rotateSamples = Rate * 300      // 5-minute files
	idleTimeout   = 5 * time.Second // audio arrives every 32 ms; silence this long = dead link
	queueLen      = 256             // ~8 s of audio frames buffered for a slow Handler
)

var buttons = map[byte]string{1: "short", 2: "long"}

// Handler receives the stream. Calls come from one goroutine, in order, decoupled from the socket
// by a queue: a slow call delays later calls but not ingestion or the archive. Assumes the Handler
// is fast and does heavy work async. If the queue fills (Handler ~8 s behind), Audio, Button and
// Info calls are dropped (archive and events.jsonl still have them); Connected and Disconnected are
// never dropped, so they always pair. Panics are recovered and logged.
type Handler interface {
	Audio(pcm []int16, wav string, offset time.Duration) // offset = end of pcm within the current archive wav
	Button(kind string)                                  // "short" | "long"
	Info(text string)
	Connected(remote string)
	Disconnected()
}

// Serve listens on addr and ingests until ctx is done. One device: a new connection replaces the
// current one (the old link is stale, e.g. the board reset without a FIN).
func Serve(ctx context.Context, addr, archiveDir string, h Handler) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return serve(ctx, ln, archiveDir, h)
}

func serve(ctx context.Context, ln net.Listener, dir string, h Handler) error {
	defer ln.Close()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	slog.Info("ingest listening", "addr", ln.Addr().String(), "archive", dir)
	defer context.AfterFunc(ctx, func() { ln.Close() })()

	q := make(chan func(), queueLen)
	qDone := make(chan struct{})
	go func() {
		defer close(qDone)
		for f := range q {
			f()
		}
	}()

	var cur net.Conn
	var curDone chan struct{}
	stop := func() {
		if cur != nil {
			cur.Close()
			<-curDone
			cur = nil
		}
	}
	// ponytail: shutdown waits for queued Handler calls to finish; a Handler stuck forever hangs it.
	defer func() { stop(); close(q); <-qDone }()

	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		stop()
		cur, curDone = c, make(chan struct{})
		go func(c net.Conn, done chan struct{}) {
			defer close(done)
			handle(c, dir, h, q)
		}(c, curDone)
	}
}

func handle(c net.Conn, dir string, h Handler, q chan func()) {
	remote := c.RemoteAddr().String()
	slog.Info("ingest connected", "remote", remote)
	rec := &recorder{dir: dir}
	logEvent(dir, rec, event{Connect: remote})
	q <- func() { safe("Connected", func() { h.Connected(remote) }) }

	// offer queues a call without blocking the socket; if the Handler is stuck it is dropped.
	dropped := 0
	offer := func(name string, f func()) {
		select {
		case q <- func() { safe(name, f) }:
			if dropped > 0 {
				slog.Warn("ingest handler caught up", "dropped_calls", dropped)
				dropped = 0
			}
		default:
			if dropped == 0 {
				slog.Warn("ingest handler queue full, dropping calls (archive unaffected)")
			}
			dropped++
		}
	}

	reason := "eof"
	r := bufio.NewReader(c)
	hdr := make([]byte, 3)
	for {
		if err := readFull(c, r, hdr); err != nil {
			reason = why(err)
			break
		}
		payload := make([]byte, binary.LittleEndian.Uint16(hdr[1:]))
		if err := readFull(c, r, payload); err != nil {
			reason = why(err)
			break
		}
		switch hdr[0] {
		case tAudio:
			if err := rec.write(payload); err != nil {
				slog.Error("ingest archive write", "err", err) // keep feeding the Handler
			}
			pcm := make([]int16, len(payload)/2)
			for i := range pcm {
				pcm[i] = int16(binary.LittleEndian.Uint16(payload[2*i:]))
			}
			wav, off := rec.name, rec.offset()
			offer("Audio", func() { h.Audio(pcm, wav, off) })
		case tButton:
			if len(payload) == 0 {
				continue
			}
			kind, ok := buttons[payload[0]]
			if !ok {
				kind = strconv.Itoa(int(payload[0]))
			}
			logEvent(dir, rec, event{Button: kind})
			offer("Button", func() { h.Button(kind) })
		case tInfo:
			text := string(payload) // ponytail: invalid UTF-8 is replaced by json.Marshal
			logEvent(dir, rec, event{Info: &text})
			offer("Info", func() { h.Info(text) })
		}
	}
	rec.close()
	c.Close()
	logEvent(dir, rec, event{Disconnect: reason})
	q <- func() { safe("Disconnected", h.Disconnected) }
	slog.Info("ingest disconnected", "remote", remote, "reason", reason)
}

func readFull(c net.Conn, r io.Reader, b []byte) error {
	c.SetReadDeadline(time.Now().Add(idleTimeout))
	_, err := io.ReadFull(r, b)
	return err
}

func why(err error) string {
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		return "idle timeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	case errors.Is(err, net.ErrClosed):
		return "replaced"
	}
	return err.Error()
}

// safe: Handler bugs must never cost the raw recording or the device connection.
func safe(name string, f func()) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("ingest handler panic", "call", name, "panic", fmt.Sprint(p))
		}
	}()
	f()
}

type event struct {
	T          string  `json:"t"`
	Button     string  `json:"button,omitempty"`
	Info       *string `json:"info,omitempty"`
	Connect    string  `json:"connect,omitempty"`
	Disconnect string  `json:"disconnect,omitempty"`
	File       *string `json:"file"` // null before the first audio frame
	OffsetS    float64 `json:"offset_s"`
}

func logEvent(dir string, rec *recorder, e event) {
	e.T = time.Now().Format("2006-01-02T15:04:05.000")
	if rec.name != "" {
		e.File = &rec.name
	}
	e.OffsetS = math.Round(rec.offset().Seconds()*1000) / 1000
	b, _ := json.Marshal(e)
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err == nil {
		_, err = f.Write(append(b, '\n'))
		f.Close()
	}
	if err != nil {
		slog.Error("ingest events.jsonl", "err", err)
	}
	slog.Info("ingest event", "event", string(b))
}

// recorder writes rotating 16 kHz mono int16 WAVs. The header is rewritten after every frame so a
// crash leaves a valid file.
type recorder struct {
	dir, name string
	f         *os.File
	bytes     int
}

func (r *recorder) offset() time.Duration {
	return time.Duration(r.bytes/2) * time.Second / Rate
}

func (r *recorder) write(b []byte) error {
	if r.f == nil || r.bytes/2 >= rotateSamples {
		if err := r.rotate(); err != nil {
			return err
		}
	}
	if _, err := r.f.Write(b); err != nil {
		return err
	}
	r.bytes += len(b)
	_, err := r.f.WriteAt(wavHeader(r.bytes), 0)
	return err
}

func (r *recorder) rotate() error {
	r.close()
	now := time.Now()
	stem := fmt.Sprintf("%s-%03d", now.Format("20060102-150405"), now.Nanosecond()/1e6)
	for i := 0; ; i++ {
		name := stem + ".wav"
		if i > 0 {
			name = fmt.Sprintf("%s_%d.wav", stem, i)
		}
		// O_EXCL: never overwrite (fast reconnect / rotate within the same millisecond).
		f, err := os.OpenFile(filepath.Join(r.dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := f.Write(wavHeader(0)); err != nil {
			f.Close()
			return err
		}
		r.f, r.name, r.bytes = f, name, 0
		return nil
	}
}

// close keeps name and bytes so a final event still points at the last file.
func (r *recorder) close() {
	if r.f != nil {
		r.f.Close()
		r.f = nil
	}
}

func wavHeader(dataLen int) []byte {
	le := binary.LittleEndian
	b := []byte("RIFF")
	b = le.AppendUint32(b, uint32(36+dataLen))
	b = append(b, "WAVEfmt "...)
	b = le.AppendUint32(b, 16)
	b = le.AppendUint16(b, 1) // PCM
	b = le.AppendUint16(b, 1) // mono
	b = le.AppendUint32(b, Rate)
	b = le.AppendUint32(b, Rate*2) // byte rate
	b = le.AppendUint16(b, 2)      // block align
	b = le.AppendUint16(b, 16)     // bits
	b = append(b, "data"...)
	return le.AppendUint32(b, uint32(dataLen))
}
