-- +goose Up
-- Times are unix milliseconds.
CREATE TABLE segments (
    id         INTEGER PRIMARY KEY,
    start_ms   INTEGER NOT NULL,
    end_ms     INTEGER NOT NULL,
    text       TEXT    NOT NULL,
    wav        TEXT    NOT NULL DEFAULT '',  -- archive file the utterance ends in
    offset_ms  INTEGER NOT NULL DEFAULT 0,   -- utterance start within wav (may be negative across a rotation)
    asr_ms     INTEGER NOT NULL DEFAULT 0,   -- transcription time
    speaker    TEXT,                         -- 'me' | 'other' | NULL until speaker ID exists
    meeting_id INTEGER REFERENCES meetings(id)
);
CREATE INDEX segments_end ON segments(end_ms);
CREATE INDEX segments_meeting ON segments(meeting_id);

CREATE TABLE commands (
    id         INTEGER PRIMARY KEY,
    ts_ms      INTEGER NOT NULL,
    text       TEXT    NOT NULL,
    segment_id INTEGER REFERENCES segments(id),
    status     TEXT    NOT NULL  -- heard | done | noop | failed
);

CREATE TABLE meetings (
    id        INTEGER PRIMARY KEY,
    start_ms  INTEGER NOT NULL,
    end_ms    INTEGER,
    source    TEXT    NOT NULL,              -- button | voice | web
    status    TEXT    NOT NULL,              -- recording | processing | done | failed
    wav       TEXT    NOT NULL DEFAULT '',
    title     TEXT    NOT NULL DEFAULT '',
    notes     TEXT    NOT NULL DEFAULT '',   -- LLM JSON: summary, decisions, action_items
    note_md   TEXT    NOT NULL DEFAULT '',   -- rendered note shown in the web UI
    transcript TEXT   NOT NULL DEFAULT '',   -- final (large model) transcript
    model     TEXT    NOT NULL DEFAULT ''    -- LLM that wrote the notes
);

-- +goose Down
DROP TABLE commands;
DROP TABLE segments;
DROP TABLE meetings;
