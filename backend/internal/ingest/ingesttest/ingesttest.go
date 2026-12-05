// Package ingesttest plays the desk mic for tests and tools: Feed streams PCM to an ingest server
// using the device wire format, ReadWAV loads 16 kHz mono WAVs. It deliberately does not import
// ingest, so the protocol here is an independent client implementation the server is tested against.
package ingesttest

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"slices"
	"time"
)

// Device wire format: [type u8][len u16 LE][payload].
const (
	Rate         = 16000
	FrameSamples = 512

	tAudio, tButton, tInfo = 1, 2, 3
)

// Press is a button press the fake device sends At this point in the audio.
type Press struct {
	At   time.Duration
	Kind string // "short" | "long"
}

// Feed acts as the device: connects to addr, sends an info frame like the firmware, then streams
// pcm as audio frames (paced in real time if realtime) with presses interleaved. A trailing partial
// frame is dropped; presses past the end are sent after the last frame.
func Feed(ctx context.Context, addr string, pcm []int16, presses []Press, realtime bool) error {
	codes := map[string]byte{"short": 1, "long": 2}
	for _, p := range presses {
		if codes[p.Kind] == 0 {
			return fmt.Errorf("unknown press kind %q", p.Kind)
		}
	}
	presses = slices.SortedFunc(slices.Values(presses), func(a, b Press) int { return cmp.Compare(a.At, b.At) })

	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer c.Close()
	send := func(typ byte, payload []byte) error {
		_, err := c.Write(append(binary.LittleEndian.AppendUint16([]byte{typ}, uint16(len(payload))), payload...))
		return err
	}
	if err := send(tInfo, []byte("reset=0 rssi=0 dropped=0 uptime_s=0 fakedevice")); err != nil {
		return err
	}
	pressUntil := func(at time.Duration) error {
		for len(presses) > 0 && presses[0].At <= at {
			if err := send(tButton, []byte{codes[presses[0].Kind]}); err != nil {
				return err
			}
			presses = presses[1:]
		}
		return nil
	}

	start := time.Now()
	frame := make([]byte, 2*FrameSamples)
	for i := 0; i+FrameSamples <= len(pcm); i += FrameSamples {
		if err := ctx.Err(); err != nil {
			return err
		}
		at := time.Duration(i) * time.Second / Rate
		if err := pressUntil(at); err != nil {
			return err
		}
		for j, s := range pcm[i : i+FrameSamples] {
			binary.LittleEndian.PutUint16(frame[2*j:], uint16(s))
		}
		if err := send(tAudio, frame); err != nil {
			return err
		}
		if realtime {
			time.Sleep(time.Until(start.Add(at + FrameSamples*time.Second/Rate))) // no drift
		}
	}
	return pressUntil(time.Duration(1<<63 - 1))
}

// ReadWAV returns the samples of a 16 kHz mono int16 PCM WAV.
func ReadWAV(path string) ([]int16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, fmt.Errorf("%s: not a WAV", path)
	}
	le := binary.LittleEndian
	fmtOK := false
	for b = b[12:]; len(b) >= 8; {
		id, n := string(b[:4]), int(le.Uint32(b[4:]))
		body := b[8:]
		if n > len(body) {
			n = len(body) // header stale after a crash: take what is there
		}
		switch id {
		case "fmt ":
			fmtOK = n >= 16 && le.Uint16(body) == 1 && le.Uint16(body[2:]) == 1 &&
				le.Uint32(body[4:]) == Rate && le.Uint16(body[14:]) == 16
		case "data":
			if !fmtOK {
				return nil, fmt.Errorf("%s: want 16 kHz mono int16 PCM", path)
			}
			pcm := make([]int16, n/2)
			for i := range pcm {
				pcm[i] = int16(le.Uint16(body[2*i:]))
			}
			return pcm, nil
		}
		b = body[min(n+n%2, len(body)):] // chunks are word aligned
	}
	return nil, fmt.Errorf("%s: no data chunk", path)
}
