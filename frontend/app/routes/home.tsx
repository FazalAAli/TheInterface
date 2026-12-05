import { useEffect, useLayoutEffect, useState } from "react";
import type { Event, Status } from "gen/ts/app/v1/app_pb";
import { client } from "~/lib/client";
import { ago, Badge, isBookmark, time } from "~/lib/ui";

export function meta() {
  return [{ title: "Live · TheInterface" }];
}

type Entry = { kind: "segment" | "command"; id: bigint; t: number; text: string; status: string };

const MAX_ENTRIES = 500; // ponytail: older lines drop off the live view; history lives in the DB

function upsert(list: Entry[], e: Entry) {
  const i = list.findIndex((x) => x.kind === e.kind && x.id === e.id);
  if (i < 0) return [...list, e].slice(-MAX_ENTRIES);
  const next = list.slice();
  next[i] = { ...list[i], text: e.text || list[i].text, status: e.status || list[i].status };
  return next;
}

async function snapshot() {
  const [st, segs, cmds] = await Promise.all([
    client.getStatus({}),
    client.listSegments({ limit: 150 }),
    client.listCommands({ limit: 50 }),
  ]);
  const from = Number(segs.segments.at(-1)?.startMs ?? 0n);
  const entries: Entry[] = [
    ...segs.segments.map((s) => ({ kind: "segment" as const, id: s.id, t: Number(s.endMs), text: s.text, status: "" })),
    ...cmds.commands
      .filter((c) => Number(c.tsMs) >= from)
      .map((c) => ({ kind: "command" as const, id: c.id, t: Number(c.tsMs), text: c.text, status: c.status })),
  ].sort((a, b) => a.t - b.t);
  return { status: st.status, entries };
}

export default function Live() {
  const [status, setStatus] = useState<Status>();
  const [entries, setEntries] = useState<Entry[]>([]);
  const [connected, setConnected] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [atBottom, setAtBottom] = useState(true);
  const [, setTick] = useState(0);

  function apply(ev: Event) {
    const t = Number(ev.timeMs);
    switch (ev.kind) {
      case "segment":
      case "command":
        setEntries((l) => upsert(l, { kind: ev.kind as Entry["kind"], id: ev.id, t, text: ev.text, status: ev.status }));
        if (ev.kind === "segment") setStatus((s) => s && { ...s, deviceSeenMs: ev.timeMs });
        break;
      case "meeting":
        setStatus((s) => s && {
          ...s,
          meetingId: ev.status === "recording" ? ev.id : s.meetingId === ev.id ? 0n : s.meetingId,
        });
        break;
      case "device":
        setStatus((s) => s && { ...s, deviceConnected: ev.status === "connected", deviceInfo: ev.text || s.deviceInfo });
        break;
    }
  }

  // Load a snapshot, then follow StreamEvents; on any failure wait and start over.
  useEffect(() => {
    const ac = new AbortController();
    (async () => {
      while (!ac.signal.aborted) {
        // Subscribe first (the server's "ready" event confirms it), buffer events while the
        // snapshot loads, then replay them on top; upsert dedupes by kind+id.
        const attempt = new AbortController();
        const signal = AbortSignal.any([ac.signal, attempt.signal]);
        let pump: Promise<void> | undefined;
        try {
          const it = client.streamEvents({}, { signal })[Symbol.asyncIterator]();
          const first = await it.next();
          if (first.done || first.value.event?.kind !== "ready") throw new Error("stream closed before ready");
          let buffer: Event[] | null = [];
          pump = (async () => {
            for (let r = await it.next(); !r.done; r = await it.next()) {
              const ev = r.value.event;
              if (ev) buffer ? buffer.push(ev) : apply(ev);
            }
          })();
          const snap = await snapshot();
          setStatus(snap.status);
          setEntries(snap.entries);
          buffer.forEach(apply);
          buffer = null;
          setConnected(true);
          setError("");
          await pump;
        } catch (e) {
          if (!ac.signal.aborted) setError(e instanceof Error ? e.message : String(e));
        } finally {
          attempt.abort();
          pump?.catch(() => {});
        }
        setConnected(false);
        await new Promise((r) => setTimeout(r, 3000));
      }
    })();
    return () => ac.abort();
  }, []);

  // Re-render every 5s so "seen … ago" stays fresh.
  useEffect(() => {
    const id = setInterval(() => setTick((n) => n + 1), 5000);
    return () => clearInterval(id);
  }, []);

  useEffect(() => {
    const onScroll = () =>
      setAtBottom(window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 80);
    window.addEventListener("scroll", onScroll, { passive: true });
    return () => window.removeEventListener("scroll", onScroll);
  }, []);

  const toBottom = () => window.scrollTo(0, document.documentElement.scrollHeight);
  useLayoutEffect(() => {
    if (atBottom) toBottom();
  }, [entries]); // eslint-disable-line react-hooks/exhaustive-deps

  async function toggleMeeting() {
    setBusy(true);
    try {
      if (status?.meetingId) await client.endMeeting({});
      else await client.startMeeting({});
      setStatus((await client.getStatus({})).status);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  const recording = !!status?.meetingId;

  return (
    <div className="flex min-h-[calc(100vh-6rem)] flex-col">
      <h1 className="sr-only">Live transcript</h1>
      <ol role="log" aria-label="Live transcript" className="flex-1 space-y-1 pb-4">
        {entries.length === 0 && <li className="py-8 text-center text-zinc-500">Nothing heard yet.</li>}
        {entries.map((e) =>
          e.kind === "segment" ? (
            <li key={`s${e.id}`} className="flex gap-3">
              <time className="shrink-0 pt-0.5 font-mono text-xs text-zinc-400">{time(e.t)}</time>
              <span>{e.text}</span>
            </li>
          ) : (
            <li
              key={`c${e.id}`}
              className={`flex flex-wrap items-center gap-2 rounded border-l-4 px-3 py-1.5 ${
                isBookmark(e.text)
                  ? "border-amber-500 bg-amber-50 dark:bg-amber-950/40"
                  : "border-sky-500 bg-sky-50 dark:bg-sky-950/40"
              }`}
            >
              <time className="font-mono text-xs text-zinc-500">{time(e.t)}</time>
              {isBookmark(e.text) ? (
                <span className="font-medium">Bookmark</span>
              ) : (
                <span>
                  <span className="font-medium">Hey Listener,</span> {e.text}
                </span>
              )}
              <Badge status={e.status} />
            </li>
          ),
        )}
      </ol>

      {!atBottom && (
        <button
          type="button"
          onClick={toBottom}
          className="sticky bottom-24 mx-auto rounded-full bg-zinc-900 px-3 py-1 text-sm text-white shadow dark:bg-zinc-100 dark:text-zinc-900"
        >
          Jump to latest
        </button>
      )}

      <section
        aria-label="Status"
        className="sticky bottom-0 -mx-4 flex flex-wrap items-center gap-x-4 gap-y-2 border-t border-zinc-200 bg-white/95 px-4 py-3 text-sm backdrop-blur dark:border-zinc-800 dark:bg-zinc-950/95"
      >
        <div className="flex min-w-0 flex-1 flex-col">
          <span className="flex items-center gap-2">
            <span
              aria-hidden
              className={`size-2.5 rounded-full ${status?.deviceConnected ? "bg-emerald-500" : "bg-zinc-400"}`}
            />
            {status?.deviceConnected ? "Device connected" : "Device offline"}
            <span className="text-zinc-500">· seen {ago(status?.deviceSeenMs ?? 0n)}</span>
          </span>
          {status?.deviceInfo && <span className="truncate text-xs text-zinc-500">{status.deviceInfo}</span>}
          <span className={`text-xs ${connected ? "text-zinc-500" : "text-amber-600 dark:text-amber-400"}`}>
            {connected ? "Live" : error ? `Reconnecting… (${error})` : "Connecting…"}
          </span>
        </div>
        <button
          type="button"
          onClick={toggleMeeting}
          disabled={busy || !status}
          aria-pressed={recording}
          className={`rounded px-3 py-2 font-medium text-white disabled:opacity-50 ${
            recording ? "bg-red-600 hover:bg-red-700" : "bg-zinc-900 hover:bg-zinc-700 dark:bg-zinc-100 dark:text-zinc-900 dark:hover:bg-zinc-300"
          }`}
        >
          {recording ? (
            <span className="flex items-center gap-2">
              <span aria-hidden className="size-2 animate-pulse rounded-full bg-white" />
              End meeting
            </span>
          ) : (
            "Start meeting"
          )}
        </button>
      </section>
    </div>
  );
}
