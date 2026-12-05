package brain

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"backend/internal/db/dbgen"
)

const (
	rate     = 16000
	tail     = 22 * 512 * time.Second / rate // speech.END_SILENCE frames of trailing silence in every utterance
	followUp = 8 * time.Second               // bare "hey listener": the next utterance within this window is the command
)

// Segmenter cuts a PCM stream into utterances. Satisfied by *speech.Segmenter.
type Segmenter interface{ Feed(pcm []int16) [][]int16 }

// Transcriber turns one utterance (16 kHz mono) into text. Satisfied by *speech.Model.
type Transcriber interface {
	Transcribe(pcm []int16) (string, error)
}

type Options struct {
	DataDir       string // meetings/<id>.wav lives here
	Segmenter     Segmenter
	Live          Transcriber                 // small.en
	Meeting       func() (Transcriber, error) // large-v3-turbo, loaded lazily on first finalize
	OpenRouterKey string
	OpenRouterURL string // default https://openrouter.ai/api/v1
	Log           *slog.Logger
}

type utterance struct {
	pcm        []int16
	start, end time.Time
	wav        string
	offset     time.Duration
}

// Listener is the pipeline: audio -> segments -> wake-phrase commands -> meetings.
type Listener struct {
	o   Options
	q   *dbgen.Queries
	log *slog.Logger

	utts chan utterance
	done chan struct{}
	wg   sync.WaitGroup // transcription worker + finalizers

	mu     sync.Mutex
	status Status
	subs   map[chan Event]struct{}
	closed bool
	meeting
}

// New recovers meetings interrupted by a crash and starts the transcription worker.
func New(db *sql.DB, o Options) (*Listener, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.OpenRouterURL == "" {
		o.OpenRouterURL = "https://openrouter.ai/api/v1"
	}
	if err := os.MkdirAll(filepath.Join(o.DataDir, "meetings"), 0o755); err != nil {
		return nil, err
	}
	l := &Listener{o: o, q: dbgen.New(db), log: o.Log,
		// ponytail: bounded queue, utterances dropped (logged) when full; Python's was unbounded.
		utts: make(chan utterance, 64), done: make(chan struct{}), subs: map[chan Event]struct{}{}}
	ids, err := l.q.RecoverMeetings(context.Background(), sql.NullInt64{Int64: ms(time.Now()), Valid: true})
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		l.log.Info("recovering meeting", "id", id)
		l.finalizeAsync(id)
	}
	l.wg.Add(1)
	go l.worker()
	return l, nil
}

// --- ingest.Handler -----------------------------------------------------------------------

// Audio takes PCM ending at offset into the archive file wav.
func (l *Listener) Audio(pcm []int16, wav string, offset time.Duration) {
	now := time.Now()
	l.mu.Lock()
	l.status.DeviceSeen = now
	l.mu.Unlock()
	l.meetingAudio(pcm, now)
	for _, u := range l.o.Segmenter.Feed(pcm) {
		dur := time.Duration(len(u)) * time.Second / rate
		// ponytail: offset is the end of this chunk, not of the utterance (the segmenter keeps up to
		// one frame of carry, ~32 ms). An utterance spanning a wav rotation gets a negative offset.
		select {
		case l.utts <- utterance{pcm: u, start: now.Add(-dur), end: now.Add(-tail), wav: wav, offset: offset - dur}:
		default:
			l.log.Warn("transcription backlog full, utterance dropped", "dur", dur)
		}
	}
}

// Button: "short" toggles the meeting, "long" bookmarks this moment.
func (l *Listener) Button(kind string) {
	if kind == "short" {
		if !l.EndMeeting("button") {
			l.StartMeeting("button")
		}
		return
	}
	now := time.Now()
	id, err := l.q.InsertCommand(context.Background(), dbgen.InsertCommandParams{TsMs: ms(now), Text: "[bookmark]", Status: "done"})
	if err != nil {
		l.log.Error("bookmark", "err", err)
		return
	}
	l.log.Info("bookmark", "id", id)
	l.publish(Event{Kind: EventCommand, ID: id, Time: now, Text: "[bookmark]", Status: "done"})
}

func (l *Listener) Info(text string) {
	l.mu.Lock()
	l.status.DeviceInfo = text
	st := "disconnected"
	if l.status.DeviceConnected {
		st = "connected"
	}
	l.mu.Unlock()
	l.publish(Event{Kind: EventDevice, Time: time.Now(), Text: text, Status: st})
}

func (l *Listener) Connected(remote string) {
	l.mu.Lock()
	l.status.DeviceConnected, l.status.DeviceRemote = true, remote
	l.mu.Unlock()
	l.publish(Event{Kind: EventDevice, Time: time.Now(), Text: remote, Status: "connected"})
}

func (l *Listener) Disconnected() {
	l.mu.Lock()
	l.status.DeviceConnected, l.status.DeviceRemote = false, ""
	l.mu.Unlock()
	l.publish(Event{Kind: EventDevice, Time: time.Now(), Status: "disconnected"})
}

// --- web ------------------------------------------------------------------------------------

func (l *Listener) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.status
}

// Subscribe fans out events. A subscriber that falls behind misses events instead of blocking.
func (l *Listener) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		close(ch)
		return ch, func() {}
	}
	l.subs[ch] = struct{}{}
	return ch, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if _, ok := l.subs[ch]; ok {
			delete(l.subs, ch)
			close(ch)
		}
	}
}

func (l *Listener) publish(e Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for ch := range l.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

// Close stops the worker and waits for meeting processing. A meeting still recording stays
// 'recording' in the DB and is finalized by crash recovery on the next start.
func (l *Listener) Close() {
	l.mu.Lock()
	l.closed = true // no new meetings or subscribers
	l.closeWavLocked()
	l.mu.Unlock()
	close(l.done)
	l.wg.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	for ch := range l.subs {
		delete(l.subs, ch)
		close(ch)
	}
}

// --- transcription worker -----------------------------------------------------------------

func (l *Listener) worker() {
	defer l.wg.Done()
	var awaiting time.Time // set by a bare wake phrase
	for {
		select {
		case <-l.done:
			return // ponytail: queued utterances are dropped on shutdown
		case u := <-l.utts:
			awaiting = l.heard(u, awaiting)
		}
	}
}

// heard transcribes and stores one utterance, then handles a wake phrase. Returns the new
// follow-up deadline.
func (l *Listener) heard(u utterance, awaiting time.Time) time.Time {
	t := time.Now()
	text, err := l.o.Live.Transcribe(u.pcm)
	text = strings.TrimSpace(text)
	if err != nil || text == "" {
		if err != nil {
			l.log.Error("transcribe", "err", err)
		}
		return awaiting
	}
	mid := l.speech()
	ctx := context.Background()
	sid, err := l.q.InsertSegment(ctx, dbgen.InsertSegmentParams{
		StartMs: ms(u.start), EndMs: ms(u.end), Text: text, Wav: u.wav, OffsetMs: u.offset.Milliseconds(),
		AsrMs: time.Since(t).Milliseconds(), MeetingID: sql.NullInt64{Int64: mid, Valid: mid != 0}})
	if err != nil {
		l.log.Error("insert segment", "err", err)
		return awaiting
	}
	l.log.Info("heard", "id", sid, "text", text, "asr_ms", time.Since(t).Milliseconds(), "backlog", len(l.utts))
	l.publish(Event{Kind: EventSegment, ID: sid, Time: u.end, Text: text})

	cmd, ok := Wake(text)
	if !ok && !u.start.After(awaiting) {
		cmd, ok = strings.TrimRight(text, ".!?"), true
	}
	switch {
	case !ok:
		return awaiting
	case cmd == "":
		l.log.Info("wake phrase, waiting for command")
		return u.end.Add(followUp)
	}
	l.command(cmd, sid, u)
	return time.Time{}
}

// command stores a wake-phrase command. Meeting start/end runs here; everything else stays
// 'heard' for future integrations.
func (l *Listener) command(cmd string, sid int64, u utterance) {
	status := "heard"
	switch MeetingIntent(cmd, l.Status().MeetingID != 0) {
	case "end":
		status = done(l.EndMeeting("voice"))
	case "start":
		status = done(l.startMeeting("voice", u.end))
	}
	id, err := l.q.InsertCommand(context.Background(), dbgen.InsertCommandParams{
		TsMs: ms(u.start), Text: cmd, SegmentID: sql.NullInt64{Int64: sid, Valid: true}, Status: status})
	if err != nil {
		l.log.Error("insert command", "err", err)
		return
	}
	l.log.Info("command", "id", id, "text", cmd, "status", status)
	l.publish(Event{Kind: EventCommand, ID: id, Time: u.start, Text: cmd, Status: status})
}

func done(ok bool) string {
	if ok {
		return "done"
	}
	return "noop"
}

func ms(t time.Time) int64 { return t.UnixMilli() }

// --- wake phrase + meeting intent (pure) ----------------------------------------------------

var (
	notWake  = map[string]bool{"listen": true, "listens": true, "listened": true, "listening": true, "listeners": true, "listenable": true}
	reStart  = regexp.MustCompile(`(?is)^\s*(?:(?:hey|hi|ok|okay|yo|a)[\s,.!]+)?(\w+)[\s,.!?:;-]*(.*)$`)
	reHey    = regexp.MustCompile(`(?is)\bhey[\s,.!]+(\w+)[\s,.!?:;-]*(.*)$`)
	reBare   = regexp.MustCompile(`(?i)^\W*(?:hey|hi|ok|okay)\W+(?:listen|listener|listening)\W*$`)
	reWord   = regexp.MustCompile(`\w+`)
	reMStart = regexp.MustCompile(`(?i)\b(start|begin|starting|beginning)\b.*\bmeeting\b`)
	reMEnd   = regexp.MustCompile(`(?i)\b(end|stop|finish|ending|stopping|close)\b.*\bmeeting\b`)
)

// Wake returns the command after the wake phrase ("" for just the phrase) and whether the
// utterance woke us. Matches at the start ("Hey Listener, ..." / "Listener ...") or after "hey"
// anywhere. Whisper often hears a lone "Hey Listener." as "Hey, listen": an utterance that is only
// that counts as a bare wake.
func Wake(text string) (string, bool) {
	if reBare.MatchString(text) {
		return "", true
	}
	for _, m := range [][]string{reStart.FindStringSubmatch(text), reHey.FindStringSubmatch(text)} {
		if m != nil && isWake(m[1]) {
			return strings.TrimSpace(strings.TrimRight(strings.TrimSpace(m[2]), ".!?")), true
		}
	}
	return "", false
}

func isWake(word string) bool {
	w := strings.ToLower(word)
	return !notWake[w] && similarity(w, "listener") >= 0.8
}

// similarity is difflib.SequenceMatcher.ratio for short words: 2*matches/total, matches found
// by recursive longest common substring.
func similarity(a, b string) float64 {
	return 2 * float64(matches(a, b)) / float64(len(a)+len(b))
}

func matches(a, b string) int {
	bi, bj, bk := 0, 0, 0
	for i := range a {
		for j := range b {
			k := 0
			for i+k < len(a) && j+k < len(b) && a[i+k] == b[j+k] {
				k++
			}
			if k > bk {
				bi, bj, bk = i, j, k
			}
		}
	}
	if bk == 0 {
		return 0
	}
	return bk + matches(a[:bi], b[:bj]) + matches(a[bi+bk:], b[bj+bk:])
}

// MeetingIntent returns "start", "end" or "". Whisper often hears "end the meeting" as "and the
// meeting", so a short command (<= 4 words) mentioning the meeting toggles it. Only short commands
// count: "remind me to stop by after the meeting" is a task, not a toggle.
func MeetingIntent(cmd string, active bool) string {
	words := reWord.FindAllString(strings.ToLower(cmd), -1)
	has := false
	for _, w := range words {
		has = has || w == "meeting"
	}
	switch {
	case !has || len(words) > 6:
		return ""
	case reMEnd.MatchString(cmd):
		return "end"
	case reMStart.MatchString(cmd):
		return "start"
	case len(words) <= 4 && active:
		return "end"
	case len(words) <= 4:
		return "start"
	}
	return ""
}
