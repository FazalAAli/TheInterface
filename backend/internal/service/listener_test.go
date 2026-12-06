package service

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"testing"
	"time"

	appv1 "backend/gen/go/app/v1"
	"backend/gen/go/app/v1/appv1connect"
	"backend/internal/brain"
	"backend/internal/db"

	"connectrpc.com/connect"
	"github.com/labstack/echo/v5"
)

type fakeLive struct {
	meeting int64
	sources []string
	events  chan brain.Event
}

func (f *fakeLive) StartMeeting(source string) bool {
	f.sources = append(f.sources, "start:"+source)
	if f.meeting != 0 {
		return false
	}
	f.meeting = 9
	return true
}

func (f *fakeLive) EndMeeting(source string) bool {
	f.sources = append(f.sources, "end:"+source)
	ok := f.meeting != 0
	f.meeting = 0
	return ok
}

func (f *fakeLive) Subscribe() (<-chan brain.Event, func()) { return f.events, func() {} }

func (f *fakeLive) Status() brain.Status {
	return brain.Status{DeviceConnected: true, DeviceInfo: "rssi=-50", DeviceSeen: time.UnixMilli(1234), MeetingID: f.meeting}
}

const seed = `
INSERT INTO meetings (id, start_ms, end_ms, source, status, title, notes, note_md, transcript) VALUES
 (1, 1000, 5000, 'button', 'done', 'Standup',
  '{"title":"Standup","summary":["Shipped P4"],"decisions":["Use Go"],"action_items":[{"owner":"me","text":"Write tests","due":null},{"owner":"Sam","text":"Review","due":"Friday"}]}',
  '# Standup', 'full transcript'),
 (2, 6000, NULL, 'web', 'recording', '', '', '', '');
INSERT INTO segments (id, start_ms, end_ms, text, speaker, meeting_id) VALUES
 (1, 1000, 2000, 'hello', 'me', 1),
 (2, 2000, 3000, 'hey listener bookmark this', NULL, NULL),
 (3, 6000, 7000, 'second meeting', NULL, 2);
INSERT INTO commands (id, ts_ms, text, segment_id, status) VALUES (1, 3000, 'bookmark this', 2, 'done');
`

func setup(t *testing.T) (appv1connect.ListenerServiceClient, *fakeLive) {
	t.Helper()
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err := db.Migrate(conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(seed); err != nil {
		t.Fatal(err)
	}
	live := &fakeLive{events: make(chan brain.Event, 1)}
	e := echo.New()
	NewListener(conn, live).Mount(e)
	srv := httptest.NewServer(e)
	t.Cleanup(func() { srv.Close(); conn.Close() })
	return appv1connect.NewListenerServiceClient(srv.Client(), srv.URL), live
}

func TestListener(t *testing.T) {
	c, live := setup(t)
	ctx := context.Background()

	st, err := c.GetStatus(ctx, connect.NewRequest(&appv1.GetStatusRequest{}))
	if err != nil || !st.Msg.Status.DeviceConnected || st.Msg.Status.DeviceSeenMs != 1234 {
		t.Fatalf("status %v %v", st, err)
	}

	segs, err := c.ListSegments(ctx, connect.NewRequest(&appv1.ListSegmentsRequest{BeforeId: 3, Limit: 1}))
	if err != nil || len(segs.Msg.Segments) != 1 || segs.Msg.Segments[0].Id != 2 {
		t.Fatalf("segments page %v %v", segs, err)
	}
	segs, _ = c.ListSegments(ctx, connect.NewRequest(&appv1.ListSegmentsRequest{MeetingId: 2}))
	if len(segs.Msg.Segments) != 1 || segs.Msg.Segments[0].Text != "second meeting" {
		t.Fatalf("segments by meeting %v", segs.Msg.Segments)
	}

	cmds, err := c.ListCommands(ctx, connect.NewRequest(&appv1.ListCommandsRequest{}))
	if err != nil || len(cmds.Msg.Commands) != 1 || cmds.Msg.Commands[0].Status != "done" {
		t.Fatalf("commands %v %v", cmds, err)
	}

	ms, err := c.ListMeetings(ctx, connect.NewRequest(&appv1.ListMeetingsRequest{}))
	if err != nil || len(ms.Msg.Meetings) != 2 || ms.Msg.Meetings[0].Id != 2 || ms.Msg.Meetings[0].EndMs != 0 {
		t.Fatalf("meetings %v %v", ms, err)
	}

	m, err := c.GetMeeting(ctx, connect.NewRequest(&appv1.GetMeetingRequest{Id: 1}))
	if err != nil {
		t.Fatal(err)
	}
	g := m.Msg
	if g.Meeting.Title != "Standup" || g.Summary[0] != "Shipped P4" || g.Decisions[0] != "Use Go" ||
		len(g.ActionItems) != 2 || g.ActionItems[0].Due != "" || g.ActionItems[1].Due != "Friday" ||
		g.Transcript != "full transcript" || len(g.Segments) != 1 {
		t.Fatalf("meeting %v", g)
	}
	if _, err := c.GetMeeting(ctx, connect.NewRequest(&appv1.GetMeetingRequest{Id: 99})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("missing meeting: %v", err)
	}

	s1, _ := c.StartMeeting(ctx, connect.NewRequest(&appv1.StartMeetingRequest{}))
	s2, _ := c.StartMeeting(ctx, connect.NewRequest(&appv1.StartMeetingRequest{}))
	e1, _ := c.EndMeeting(ctx, connect.NewRequest(&appv1.EndMeetingRequest{}))
	e2, _ := c.EndMeeting(ctx, connect.NewRequest(&appv1.EndMeetingRequest{}))
	if !s1.Msg.Started || s2.Msg.Started || !e1.Msg.Ended || e2.Msg.Ended || live.sources[0] != "start:web" || live.sources[2] != "end:web" {
		t.Fatalf("start/end %v %v %v %v %v", s1.Msg, s2.Msg, e1.Msg, e2.Msg, live.sources)
	}
}

func TestStreamEvents(t *testing.T) {
	c, live := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	live.events <- brain.Event{Kind: brain.EventCommand, ID: 4, Time: time.UnixMilli(42), Text: "take a note", Status: "heard"}
	stream, err := c.StreamEvents(ctx, connect.NewRequest(&appv1.StreamEventsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if !stream.Receive() || stream.Msg().Event.Kind != "ready" {
		t.Fatalf("want ready first: %v", stream.Err())
	}
	if !stream.Receive() {
		t.Fatal(stream.Err())
	}
	ev := stream.Msg().Event
	if ev.Kind != "command" || ev.Id != 4 || ev.TimeMs != 42 || ev.Text != "take a note" || ev.Status != "heard" {
		t.Fatalf("event %v", ev)
	}
	close(live.events)
	if stream.Receive() {
		t.Fatal("stream should end when the feed closes")
	}
	if err := stream.Err(); err != nil {
		t.Fatal(err)
	}
}
