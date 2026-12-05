package brain

import (
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"backend/internal/db"
)

func TestWake(t *testing.T) {
	cases := map[string]any{ // want command, or nil for no wake
		"Hey Listener, remind me to call Sam.":                         "remind me to call Sam",
		"listener remind me to call Sam at 3 o'clock tomorrow":         "remind me to call Sam at 3 o'clock tomorrow",
		"Hey, Lisner. Add milk to the list.":                           "Add milk to the list",
		"Hey listener.":                                                "",
		"Hey, listen":                                                  "", // Whisper's usual take on a lone "Hey Listener."
		"Okay, listener, note that the launch moved to next Tuesday.":  "note that the launch moved to next Tuesday",
		"So anyway, hey Listener, note that the demo moved to Friday.": "note that the demo moved to Friday",
		"Hey, listen, I think we should ship it.":                      nil,
		"Listen, I think we should ship it.":                           nil,
		"Our listeners really liked the episode.":                      nil,
		"The quarterly numbers look fine.":                             nil,
		"Hey Sam, how are you?":                                        nil,
		"I was listening to a podcast.":                                nil,
	}
	for text, want := range cases {
		cmd, ok := Wake(text)
		if ok != (want != nil) || (ok && cmd != want) {
			t.Errorf("Wake(%q) = %q, %v; want %v", text, cmd, ok, want)
		}
	}
}

func TestMeetingIntent(t *testing.T) {
	for _, c := range []struct {
		cmd    string
		active bool
		want   string
	}{
		{"start the meeting", false, "start"}, {"end the meeting", true, "end"},
		{"and the meeting", true, "end"}, {"the meeting", false, "start"},
		{"stop meeting", true, "end"}, {"note that the meeting moved to Tuesday", true, ""},
		{"remind me to call Sam", true, ""}, {"remind me to stop by after the meeting", true, ""},
		{"let's start the weekly meeting", false, "start"},
	} {
		if got := MeetingIntent(c.cmd, c.active); got != c.want {
			t.Errorf("MeetingIntent(%q, %v) = %q; want %q", c.cmd, c.active, got, c.want)
		}
	}
}

// Fake audio: an utterance is a chunk whose first sample is 1; sample 1 indexes the script.
type fakeSeg struct{}

func (fakeSeg) Feed(pcm []int16) [][]int16 {
	if pcm[0] == 1 {
		return [][]int16{pcm}
	}
	return nil
}

type fakeASR []string

func (f fakeASR) Transcribe(pcm []int16) (string, error) { return f[pcm[1]], nil }

type constASR string

func (c constASR) Transcribe([]int16) (string, error) { return string(c), nil }

func say(i int) []int16 { p := make([]int16, rate); p[0], p[1] = 1, int16(i); return p }

var silence = make([]int16, 512)

func testDB(t *testing.T) *sql.DB {
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err := db.Migrate(conn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func openRouter(t *testing.T, status int, calls *atomic.Int32) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("bad request %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		notes := `Here you go: {"title": "Deck review", "summary": ["Reviewed the deck"], "decisions": ["Ship Friday"],
			"action_items": [{"owner": "me", "text": "Send the deck", "due": "Friday"}, {"owner": "Sam", "text": "Book a room", "due": null}]}`
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": notes}}}})
	}))
	t.Cleanup(s.Close)
	return s
}

func newListener(t *testing.T, conn *sql.DB, dir, url string, script fakeASR, turbo string) *Listener {
	l, err := New(conn, Options{DataDir: dir, Segmenter: fakeSeg{}, Live: script,
		Meeting:       func() (Transcriber, error) { return constASR(turbo), nil },
		OpenRouterKey: "test-key", OpenRouterURL: url,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func next(t *testing.T, ch <-chan Event, kind EventKind, status string) Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e := <-ch:
			if e.Kind == kind && e.Status == status {
				return e
			}
		case <-timeout:
			t.Fatalf("no %s/%s event", kind, status)
		}
	}
}

func TestFlow(t *testing.T) {
	backoff = time.Millisecond
	conn, dir := testDB(t), t.TempDir()
	var calls atomic.Int32
	srv := openRouter(t, 200, &calls)
	script := fakeASR{
		"Hey Listener, remind me to call Sam.",
		"Hey, listen",
		"start the meeting",
		"I'll send the deck on Friday.",
		"Hey Listener, and the meeting.",
	}
	l := newListener(t, conn, dir, srv.URL, script, "I'll send the deck on Friday. Sam books a room.")
	defer l.Close()
	ev, unsub := l.Subscribe()
	defer unsub()

	l.Connected("10.0.0.9:1234")
	if e := next(t, ev, EventDevice, "connected"); e.Text != "10.0.0.9:1234" || !l.Status().DeviceConnected {
		t.Fatalf("connected: %+v %+v", e, l.Status())
	}
	l.Audio(silence, "a.wav", time.Second)
	l.Audio(say(0), "a.wav", 2*time.Second)
	if e := next(t, ev, EventSegment, ""); e.Text != script[0] {
		t.Fatalf("segment %+v", e)
	}
	if e := next(t, ev, EventCommand, "heard"); e.Text != "remind me to call Sam" {
		t.Fatalf("command %+v", e)
	}
	var wav string
	var off int64
	conn.QueryRow("SELECT wav, offset_ms FROM segments WHERE id = 1").Scan(&wav, &off)
	if wav != "a.wav" || off != 1000 {
		t.Fatalf("segment wav %q offset %d", wav, off)
	}

	// Bare wake, then the follow-up utterance is the command.
	l.Audio(say(1), "a.wav", 3*time.Second)
	l.Audio(say(2), "a.wav", 4*time.Second)
	m := next(t, ev, EventMeeting, "recording")
	if e := next(t, ev, EventCommand, "done"); e.Text != "start the meeting" {
		t.Fatalf("command %+v", e)
	}
	if l.Status().MeetingID != m.ID || l.StartMeeting("web") {
		t.Fatal("meeting should be recording, and a second start is a noop")
	}
	l.Audio(say(3), "a.wav", 5*time.Second)
	l.Audio(say(4), "a.wav", 6*time.Second)
	next(t, ev, EventMeeting, "processing")
	if e := next(t, ev, EventMeeting, "done"); e.ID != m.ID || e.Text != "Deck review" {
		t.Fatalf("meeting done %+v", e)
	}

	var n int
	conn.QueryRow("SELECT count(*) FROM segments WHERE meeting_id = ?", m.ID).Scan(&n)
	if n != 2 { // "I'll send the deck" + "and the meeting"
		t.Fatalf("meeting segments = %d", n)
	}
	var title, notes, md, transcript, model, source, status string
	conn.QueryRow("SELECT title, notes, note_md, transcript, model, source, status FROM meetings WHERE id = ?", m.ID).
		Scan(&title, &notes, &md, &transcript, &model, &source, &status)
	if status != "done" || source != "voice" || model != models[0] || !strings.HasPrefix(transcript, "I'll send") {
		t.Fatalf("meeting row: %q %q %q %q", status, source, model, transcript)
	}
	var parsed Notes
	if err := json.Unmarshal([]byte(notes), &parsed); err != nil || len(parsed.ActionItems) != 2 {
		t.Fatalf("notes %q: %v", notes, err)
	}
	for _, want := range []string{"# Deck review", "## My action items\n- [ ] Send the deck — due Friday", "- [ ] Book a room (Sam)", transcript} {
		if !strings.Contains(md, want) {
			t.Errorf("note_md missing %q:\n%s", want, md)
		}
	}
	// wav = backfill (at least "start the meeting"; the test feeds audio faster than real time) + 2 utterances.
	if fi, err := os.Stat(filepath.Join(dir, "meetings", "1.wav")); err != nil || fi.Size() < 44+3*2*rate {
		t.Fatalf("wav: %v %v", fi, err)
	}

	// Long press bookmarks; short press toggles a meeting; auto-end after silence.
	l.Button("long")
	if e := next(t, ev, EventCommand, "done"); e.Text != "[bookmark]" {
		t.Fatalf("bookmark %+v", e)
	}
	l.Button("short")
	next(t, ev, EventMeeting, "recording")
	autoEnd = 0
	defer func() { autoEnd = 10 * time.Minute }()
	time.Sleep(time.Millisecond)
	l.Audio(silence, "a.wav", 7*time.Second)
	next(t, ev, EventMeeting, "processing")
	if e := next(t, ev, EventMeeting, "done"); e.Text != "Empty meeting" || calls.Load() != 1 {
		t.Fatalf("empty meeting %+v, llm calls %d", e, calls.Load())
	}
}

func TestCrashRecovery(t *testing.T) {
	backoff = time.Millisecond
	conn, dir := testDB(t), t.TempDir()
	var calls atomic.Int32
	srv := openRouter(t, 500, &calls) // LLM down: the note is still written with the transcript
	os.MkdirAll(filepath.Join(dir, "meetings"), 0o755)
	// Crashed mid-recording: header sizes never patched.
	os.WriteFile(filepath.Join(dir, "meetings", "7.wav"), append(wavHeader(0), make([]byte, 4*rate)...), 0o644)
	conn.Exec("INSERT INTO meetings (id, start_ms, source, status, wav) VALUES (7, 1000, 'web', 'recording', 'meetings/7.wav')")

	l := newListener(t, conn, dir, srv.URL, nil, "We agreed on the plan.")
	l.Close() // waits for processing

	var status, title, md, transcript string
	var end sql.NullInt64
	conn.QueryRow("SELECT status, title, note_md, transcript, end_ms FROM meetings WHERE id = 7").Scan(&status, &title, &md, &transcript, &end)
	if status != "done" || title != "Meeting summary failed" || transcript != "We agreed on the plan." || !end.Valid {
		t.Fatalf("recovered: %q %q %q %v", status, title, transcript, end)
	}
	if !strings.Contains(md, transcript) || calls.Load() != 6 {
		t.Fatalf("note_md %q, llm calls %d", md, calls.Load())
	}
}
