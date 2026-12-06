// fakedevice streams a 16 kHz mono int16 WAV to an ingest server using the desk mic's wire format,
// standing in for the ESP32.
//
//	go run ./cmd/fakedevice -press 2s=short,9.5s=long archive/20261204-231042-742.wav
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"time"

	"backend/internal/ingest/ingesttest"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8081", "ingest server")
	press := flag.String("press", "", "button presses as offset=kind, comma separated (e.g. 1.5s=short,10s=long)")
	fast := flag.Bool("fast", false, "send as fast as possible instead of in real time")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: fakedevice [flags] file.wav")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	var presses []ingesttest.Press
	for p := range strings.SplitSeq(*press, ",") {
		if p == "" {
			continue
		}
		at, kind, _ := strings.Cut(p, "=")
		d, err := time.ParseDuration(at)
		if err != nil {
			log.Fatalf("-press %q: %v", p, err)
		}
		presses = append(presses, ingesttest.Press{At: d, Kind: kind})
	}
	pcm, err := ingesttest.ReadWAV(flag.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := ingesttest.Feed(ctx, *addr, pcm, presses, !*fast); err != nil {
		log.Fatal(err)
	}
}
