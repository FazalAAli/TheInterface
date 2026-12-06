package brain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"backend/internal/db/dbgen"
)

var (
	autoEnd = 10 * time.Minute // no speech this long: the meeting ends itself
	backoff = time.Second      // LLM retry backoff base (1 s, 2 s, 4 s)
	models  = []string{"anthropic/claude-sonnet-5.5", "anthropic/claude-haiku-5.5"}
)

const ringLen = 10 * rate // samples of recent audio kept for backfilling a voice-started meeting

const prompt = `You turn a raw meeting transcript into notes. The transcript comes from a single desk
microphone belonging to the OWNER, with no speaker labels; it may contain ASR errors and the
owner's voice-assistant commands ("Hey Listener, ...") which you must ignore.

Return ONLY a JSON object:
{"title": "<3-8 word title>",
 "summary": ["<bullet>", ...],
 "decisions": ["<decision>", ...],
 "action_items": [{"owner": "me" | "<name>" | "unassigned", "text": "<imperative task>", "due": "<due date phrase or null>"}]}

owner = "me" when the item is for the OWNER: first-person commitments ("I'll", "I will", "let me",
"I need to") or things explicitly asked of the person being addressed as "you" by name-less
requests aimed at the owner. There are no speaker labels, so you cannot tell who said an "I'll ...":
EVERY first-person commitment is owner "me", never "unassigned" (false positives are fine; the
owner triages them). Items clearly taken by a named person get that name. Keep "text"
short and self-contained (someone reading it in a todo list without context must understand it).
Use empty lists when there is nothing.`

// meeting is the recording state, guarded by Listener.mu (Status.MeetingID is the active id).
type meeting struct {
	wav        *os.File
	recent     []chunk // last ~10 s of audio
	lastSpeech time.Time

	turboMu sync.Mutex // guards turbo; also serializes heavy re-transcription (one at a time)
	turbo   Transcriber
}

type chunk struct {
	t   time.Time
	pcm []int16
}

// StartMeeting starts recording from now. False if a meeting is already recording.
func (l *Listener) StartMeeting(source string) bool { return l.startMeeting(source, time.Time{}) }

// startMeeting backfills audio from since (zero = none): a voice "start meeting" is recognized
// ~2.5 s after it's said, so the meeting starts at the end of the command, not at recognition.
func (l *Listener) startMeeting(source string, since time.Time) bool {
	now := time.Now()
	l.mu.Lock()
	if l.status.MeetingID != 0 || l.closed {
		l.mu.Unlock()
		return false
	}
	id, err := l.openMeeting(source, since, now)
	l.mu.Unlock()
	if err != nil {
		l.log.Error("start meeting", "err", err)
		return false
	}
	l.log.Info("meeting started", "id", id, "source", source)
	l.publish(Event{Kind: EventMeeting, ID: id, Time: now, Status: "recording"})
	return true
}

func (l *Listener) openMeeting(source string, since, now time.Time) (int64, error) {
	ctx := context.Background()
	id, err := l.q.InsertMeeting(ctx, dbgen.InsertMeetingParams{StartMs: ms(now), Source: source})
	if err != nil {
		return 0, err
	}
	rel := filepath.Join("meetings", fmt.Sprintf("%d.wav", id))
	f, err := os.Create(filepath.Join(l.o.DataDir, rel))
	if err == nil {
		_, err = f.Write(wavHeader(0))
	}
	if err == nil && !since.IsZero() {
		for _, c := range l.recent {
			if !c.t.Before(since) {
				binary.Write(f, binary.LittleEndian, c.pcm)
			}
		}
	}
	if err == nil {
		err = l.q.SetMeetingWav(ctx, dbgen.SetMeetingWavParams{Wav: rel, ID: id})
	}
	if err != nil {
		if f != nil {
			f.Close()
		}
		l.q.FailMeeting(ctx, id)
		return 0, err
	}
	l.wav, l.status.MeetingID, l.lastSpeech = f, id, now
	return id, nil
}

// EndMeeting stops recording and processes the meeting in the background. False if none is recording.
func (l *Listener) EndMeeting(source string) bool {
	l.mu.Lock()
	id := l.status.MeetingID
	if id == 0 || l.closed {
		l.mu.Unlock()
		return false
	}
	l.closeWavLocked()
	l.status.MeetingID = 0
	l.mu.Unlock()
	now := time.Now()
	if err := l.q.EndMeeting(context.Background(), dbgen.EndMeetingParams{EndMs: sql.NullInt64{Int64: ms(now), Valid: true}, ID: id}); err != nil {
		l.log.Error("end meeting", "id", id, "err", err)
	}
	l.log.Info("meeting ended, processing", "id", id, "source", source)
	l.publish(Event{Kind: EventMeeting, ID: id, Time: now, Status: "processing"})
	l.finalizeAsync(id)
	return true
}

// meetingAudio records every chunk while a meeting is active and ends forgotten meetings.
func (l *Listener) meetingAudio(pcm []int16, now time.Time) {
	l.mu.Lock()
	l.recent = append(l.recent, chunk{now, append([]int16(nil), pcm...)})
	n := 0
	for _, c := range l.recent {
		n += len(c.pcm)
	}
	for n > ringLen && len(l.recent) > 1 {
		n -= len(l.recent[0].pcm)
		l.recent = l.recent[1:]
	}
	if l.wav != nil {
		if err := binary.Write(l.wav, binary.LittleEndian, pcm); err != nil {
			l.log.Error("meeting wav", "err", err)
		}
	}
	stale := l.status.MeetingID != 0 && now.Sub(l.lastSpeech) > autoEnd
	l.mu.Unlock()
	if stale {
		l.EndMeeting("auto: silence")
	}
}

// speech marks that someone spoke and returns the recording meeting id (0 = none).
func (l *Listener) speech() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastSpeech = time.Now()
	return l.status.MeetingID
}

// closeWavLocked patches the RIFF sizes and closes the meeting wav. The meeting id stays set.
func (l *Listener) closeWavLocked() {
	if l.wav == nil {
		return
	}
	if end, err := l.wav.Seek(0, io.SeekCurrent); err == nil {
		l.wav.Seek(0, io.SeekStart)
		l.wav.Write(wavHeader(uint32(end - 44)))
	}
	if err := l.wav.Close(); err != nil {
		l.log.Error("meeting wav close", "err", err)
	}
	l.wav = nil
}

// wavHeader is the 44-byte header of 16 kHz mono 16-bit PCM.
func wavHeader(dataLen uint32) []byte {
	b := []byte("RIFF")
	for _, v := range []any{36 + dataLen, []byte("WAVEfmt "), uint32(16), uint16(1), uint16(1),
		uint32(rate), uint32(rate * 2), uint16(2), uint16(16), []byte("data"), dataLen} {
		b, _ = binary.Append(b, binary.LittleEndian, v)
	}
	return b
}

// --- processing -------------------------------------------------------------------------------

func (l *Listener) finalizeAsync(id int64) {
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				l.failed(id, fmt.Errorf("panic: %v", r))
			}
		}()
		if err := l.finalize(id); err != nil {
			l.failed(id, err)
		}
	}()
}

func (l *Listener) failed(id int64, err error) {
	l.log.Error("meeting processing failed; audio kept", "id", id, "err", err)
	l.q.FailMeeting(context.Background(), id)
	l.publish(Event{Kind: EventMeeting, ID: id, Time: time.Now(), Status: "failed"})
}

type Notes struct {
	Title       string   `json:"title"`
	Summary     []string `json:"summary"`
	Decisions   []string `json:"decisions"`
	ActionItems []struct {
		Owner string `json:"owner"`
		Text  string `json:"text"`
		Due   string `json:"due,omitempty"`
	} `json:"action_items"`
}

func (l *Listener) finalize(id int64) error {
	ctx := context.Background()
	m, err := l.q.GetMeeting(ctx, id)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(l.o.DataDir, m.Wav))
	if err != nil {
		return err
	}
	// Header sizes are wrong after a crash, so ignore them: samples are everything after byte 44.
	pcm := make([]int16, max(0, len(raw)-44)/2)
	if len(raw) > 44 {
		binary.Read(bytes.NewReader(raw[44:44+2*len(pcm)]), binary.LittleEndian, pcm)
	}
	transcript := ""
	if len(pcm) > rate {
		if transcript, err = l.retranscribe(pcm); err != nil {
			return err
		}
	}
	notes, model := Notes{Title: "Empty meeting"}, ""
	if transcript != "" {
		if notes, model, err = l.llmNotes(transcript); err != nil { // keep the transcript even if the LLM is down
			l.log.Error("meeting notes", "id", id, "err", err)
			notes = Notes{Title: "Meeting (summary failed)", Summary: []string{"LLM error: " + err.Error()}}
		}
	}
	notes.Title = slug(notes.Title)
	js, _ := json.Marshal(notes)
	start := time.UnixMilli(m.StartMs)
	end := time.UnixMilli(m.EndMs.Int64)
	if err := l.q.FinishMeeting(ctx, dbgen.FinishMeetingParams{Title: notes.Title, Notes: string(js),
		NoteMd: noteMD(id, start, end.Sub(start), notes, transcript, model), Transcript: transcript, Model: model, ID: id}); err != nil {
		return err
	}
	l.log.Info("meeting done", "id", id, "title", notes.Title, "audio_s", len(pcm)/rate)
	l.publish(Event{Kind: EventMeeting, ID: id, Time: time.Now(), Text: notes.Title, Status: "done"})
	return nil
}

func (l *Listener) retranscribe(pcm []int16) (string, error) {
	l.turboMu.Lock()
	defer l.turboMu.Unlock()
	if l.turbo == nil {
		t, err := l.o.Meeting()
		if err != nil {
			return "", err
		}
		l.turbo = t
	}
	text, err := l.turbo.Transcribe(pcm)
	return strings.TrimSpace(text), err
}

var reSlug = regexp.MustCompile(`[^\w\- ]`)

func slug(s string) string {
	s = strings.TrimSpace(reSlug.ReplaceAllString(s, ""))
	if len(s) > 60 {
		s = strings.TrimSpace(s[:60])
	}
	if s == "" {
		return "Meeting"
	}
	return s
}

func noteMD(id int64, start time.Time, dur time.Duration, n Notes, transcript, model string) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	section := func(name string, lines []string) {
		p("## %s", name)
		if len(lines) == 0 {
			lines = []string{"- (none)"}
		}
		p("%s\n", strings.Join(lines, "\n"))
	}
	bullets := func(xs []string) (out []string) {
		for _, x := range xs {
			out = append(out, "- "+x)
		}
		return
	}
	var mine, other []string
	for _, a := range n.ActionItems {
		s := "- [ ] " + a.Text
		if a.Due != "" {
			s += " — due " + a.Due
		}
		if strings.EqualFold(a.Owner, "me") {
			mine = append(mine, s)
		} else {
			other = append(other, s+" ("+a.Owner+")")
		}
	}
	if transcript == "" {
		transcript = "(empty)"
	}
	p("---\ndate: %s\ntime: %s\nduration_min: %.0f\ntags: [meeting, listener]\nmeeting_id: %d\nsummary_model: %s\n---\n",
		start.Format("2006-01-02"), start.Format("15:04"), dur.Minutes(), id, model)
	p("# %s\n", n.Title)
	section("Summary", bullets(n.Summary))
	section("Decisions", bullets(n.Decisions))
	section("My action items", mine)
	section("Other action items", other)
	p("## Transcript\n\n<details><summary>Full transcript (auto, may contain errors)</summary>\n\n%s\n\n</details>", transcript)
	return b.String()
}

// --- OpenRouter -------------------------------------------------------------------------------

var reJSON = regexp.MustCompile(`(?s)\{.*\}`)

// llmNotes asks each model in turn (3 tries each, exponential backoff) for the notes JSON.
func (l *Listener) llmNotes(transcript string) (Notes, string, error) {
	if l.o.OpenRouterKey == "" {
		return Notes{}, "", errors.New("OPENROUTER_API_KEY not set")
	}
	var last error
	for _, model := range models {
		for try := range 3 {
			var n Notes
			if last = l.chat(model, transcript, &n); last == nil {
				return n, model, nil
			}
			l.log.Warn("llm", "model", model, "try", try, "err", last)
			time.Sleep(backoff << try)
		}
	}
	return Notes{}, "", fmt.Errorf("LLM failed on all models: %w", last)
}

func (l *Listener) chat(model, user string, out *Notes) error {
	body, _ := json.Marshal(map[string]any{"model": model, "temperature": 0.2, "messages": []map[string]string{
		{"role": "system", "content": prompt}, {"role": "user", "content": user}}})
	req, err := http.NewRequest("POST", strings.TrimRight(l.o.OpenRouterURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+l.o.OpenRouterKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Title", "TheInterface")
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("openrouter: %s", resp.Status)
	}
	var r struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return err
	}
	if len(r.Choices) == 0 {
		return errors.New("openrouter: no choices")
	}
	js := reJSON.FindString(r.Choices[0].Message.Content)
	if js == "" {
		return errors.New("openrouter: no JSON object in reply")
	}
	return json.Unmarshal([]byte(js), out)
}
