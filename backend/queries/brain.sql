-- name: InsertSegment :one
INSERT INTO segments (start_ms, end_ms, text, wav, offset_ms, asr_ms, meeting_id)
VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id;

-- name: InsertCommand :one
INSERT INTO commands (ts_ms, text, segment_id, status) VALUES (?, ?, ?, ?) RETURNING id;

-- name: SetCommandStatus :exec
UPDATE commands SET status = ? WHERE id = ?;

-- name: InsertMeeting :one
INSERT INTO meetings (start_ms, source, status) VALUES (?, ?, 'recording') RETURNING id;

-- name: SetMeetingWav :exec
UPDATE meetings SET wav = ? WHERE id = ?;

-- name: EndMeeting :exec
UPDATE meetings SET end_ms = ?, status = 'processing' WHERE id = ?;

-- name: RecoverMeetings :many
UPDATE meetings SET status = 'processing', end_ms = COALESCE(end_ms, sqlc.arg(now_ms))
WHERE status IN ('recording', 'processing') RETURNING id;

-- name: GetMeeting :one
SELECT * FROM meetings WHERE id = ?;

-- name: FinishMeeting :exec
UPDATE meetings SET title = ?, notes = ?, note_md = ?, transcript = ?, model = ?, status = 'done'
WHERE id = ?;

-- name: FailMeeting :exec
UPDATE meetings SET status = 'failed' WHERE id = ?;
