package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	appv1 "backend/gen/go/app/v1"
	"backend/gen/go/app/v1/appv1connect"
	"backend/internal/brain"

	"connectrpc.com/connect"
	"github.com/labstack/echo/v5"
)

// Live is the running brain: meeting control and the live event feed.
type Live interface {
	StartMeeting(source string) bool
	EndMeeting(source string) bool
	Subscribe() (<-chan brain.Event, func())
	Status() brain.Status
}

// Listener serves ListenerService: DB reads plus the live brain.
type Listener struct {
	db   *sql.DB
	live Live
}

func NewListener(db *sql.DB, live Live) *Listener {
	return &Listener{db: db, live: live}
}

func (l *Listener) Mount(e *echo.Echo) {
	path, handler := appv1connect.NewListenerServiceHandler(l)
	e.Any(path+"*", echo.WrapHandler(handler))
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func (l *Listener) GetStatus(context.Context, *connect.Request[appv1.GetStatusRequest]) (*connect.Response[appv1.GetStatusResponse], error) {
	s := l.live.Status()
	return connect.NewResponse(&appv1.GetStatusResponse{Status: &appv1.Status{
		DeviceConnected: s.DeviceConnected,
		DeviceRemote:    s.DeviceRemote,
		DeviceInfo:      s.DeviceInfo,
		DeviceSeenMs:    ms(s.DeviceSeen),
		MeetingId:       s.MeetingID,
	}}), nil
}

func (l *Listener) StreamEvents(ctx context.Context, _ *connect.Request[appv1.StreamEventsRequest], stream *connect.ServerStream[appv1.StreamEventsResponse]) error {
	ch, cancel := l.live.Subscribe()
	defer cancel()
	// "ready" tells the client it is subscribed, so a snapshot loaded after it misses nothing.
	if err := stream.Send(&appv1.StreamEventsResponse{Event: &appv1.Event{Kind: "ready"}}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			if err := stream.Send(&appv1.StreamEventsResponse{Event: &appv1.Event{
				Kind:   string(ev.Kind),
				Id:     ev.ID,
				TimeMs: ms(ev.Time),
				Text:   ev.Text,
				Status: ev.Status,
			}}); err != nil {
				return err
			}
		}
	}
}

// page turns (before_id, limit) into SQL args: before_id 0 means newest.
func page(beforeID int64, limit int32) (int64, int32) {
	if beforeID <= 0 {
		beforeID = 1<<63 - 1
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	return beforeID, limit
}

const segmentCols = `id, start_ms, end_ms, text, COALESCE(speaker, ''), COALESCE(meeting_id, 0)`

func scanSegments(rows *sql.Rows, err error) ([]*appv1.Segment, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*appv1.Segment
	for rows.Next() {
		s := &appv1.Segment{}
		if err := rows.Scan(&s.Id, &s.StartMs, &s.EndMs, &s.Text, &s.Speaker, &s.MeetingId); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (l *Listener) ListSegments(ctx context.Context, req *connect.Request[appv1.ListSegmentsRequest]) (*connect.Response[appv1.ListSegmentsResponse], error) {
	before, limit := page(req.Msg.BeforeId, req.Msg.Limit)
	m := req.Msg.MeetingId
	segs, err := scanSegments(l.db.QueryContext(ctx,
		`SELECT `+segmentCols+` FROM segments WHERE id < ? AND (? = 0 OR meeting_id = ?) ORDER BY id DESC LIMIT ?`,
		before, m, m, limit))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&appv1.ListSegmentsResponse{Segments: segs}), nil
}

func (l *Listener) ListCommands(ctx context.Context, req *connect.Request[appv1.ListCommandsRequest]) (*connect.Response[appv1.ListCommandsResponse], error) {
	before, limit := page(req.Msg.BeforeId, req.Msg.Limit)
	rows, err := l.db.QueryContext(ctx,
		`SELECT id, ts_ms, text, COALESCE(segment_id, 0), status FROM commands WHERE id < ? ORDER BY id DESC LIMIT ?`,
		before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	res := &appv1.ListCommandsResponse{}
	for rows.Next() {
		c := &appv1.Command{}
		if err := rows.Scan(&c.Id, &c.TsMs, &c.Text, &c.SegmentId, &c.Status); err != nil {
			return nil, err
		}
		res.Commands = append(res.Commands, c)
	}
	return connect.NewResponse(res), rows.Err()
}

const meetingCols = `id, start_ms, COALESCE(end_ms, 0), source, status, title`

func scanMeeting(s interface{ Scan(...any) error }, m *appv1.Meeting, extra ...any) error {
	return s.Scan(append([]any{&m.Id, &m.StartMs, &m.EndMs, &m.Source, &m.Status, &m.Title}, extra...)...)
}

func (l *Listener) ListMeetings(ctx context.Context, req *connect.Request[appv1.ListMeetingsRequest]) (*connect.Response[appv1.ListMeetingsResponse], error) {
	before, limit := page(req.Msg.BeforeId, req.Msg.Limit)
	rows, err := l.db.QueryContext(ctx,
		`SELECT `+meetingCols+` FROM meetings WHERE id < ? ORDER BY id DESC LIMIT ?`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	res := &appv1.ListMeetingsResponse{}
	for rows.Next() {
		m := &appv1.Meeting{}
		if err := scanMeeting(rows, m); err != nil {
			return nil, err
		}
		res.Meetings = append(res.Meetings, m)
	}
	return connect.NewResponse(res), rows.Err()
}

// notes is the LLM JSON stored in meetings.notes.
type notes struct {
	Summary     []string `json:"summary"`
	Decisions   []string `json:"decisions"`
	ActionItems []struct {
		Owner string  `json:"owner"`
		Text  string  `json:"text"`
		Due   *string `json:"due"`
	} `json:"action_items"`
}

func (l *Listener) GetMeeting(ctx context.Context, req *connect.Request[appv1.GetMeetingRequest]) (*connect.Response[appv1.GetMeetingResponse], error) {
	res := &appv1.GetMeetingResponse{Meeting: &appv1.Meeting{}}
	var raw string
	err := scanMeeting(l.db.QueryRowContext(ctx,
		`SELECT `+meetingCols+`, notes, note_md, transcript FROM meetings WHERE id = ?`, req.Msg.Id),
		res.Meeting, &raw, &res.NoteMd, &res.Transcript)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	if raw != "" {
		var n notes
		// ponytail: bad notes JSON just means no structured fields; note_md still renders.
		if json.Unmarshal([]byte(raw), &n) == nil {
			res.Summary, res.Decisions = n.Summary, n.Decisions
			for _, a := range n.ActionItems {
				item := &appv1.ActionItem{Owner: a.Owner, Text: a.Text}
				if a.Due != nil {
					item.Due = *a.Due
				}
				res.ActionItems = append(res.ActionItems, item)
			}
		}
	}
	res.Segments, err = scanSegments(l.db.QueryContext(ctx,
		`SELECT `+segmentCols+` FROM segments WHERE meeting_id = ? ORDER BY id`, req.Msg.Id))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(res), nil
}

func (l *Listener) StartMeeting(context.Context, *connect.Request[appv1.StartMeetingRequest]) (*connect.Response[appv1.StartMeetingResponse], error) {
	return connect.NewResponse(&appv1.StartMeetingResponse{Started: l.live.StartMeeting("web")}), nil
}

func (l *Listener) EndMeeting(context.Context, *connect.Request[appv1.EndMeetingRequest]) (*connect.Response[appv1.EndMeetingResponse], error) {
	return connect.NewResponse(&appv1.EndMeetingResponse{Ended: l.live.EndMeeting("web")}), nil
}
