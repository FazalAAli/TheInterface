import { useEffect } from "react";
import { Link, useRevalidator } from "react-router";
import type { ActionItem } from "gen/ts/app/v1/app_pb";
import { client } from "~/lib/client";
import { Badge, dateTime, duration } from "~/lib/ui";
import type { Route } from "./+types/meeting";

export function meta({ data }: Route.MetaArgs) {
  return [{ title: `${data?.meeting?.title || "Meeting"} · TheInterface` }];
}

export const clientLoader = ({ params }: Route.ClientLoaderArgs) => client.getMeeting({ id: BigInt(params.id) });

// "me" first, named owners A-Z, "unassigned" last.
function byOwner(items: ActionItem[]) {
  const rank = (o: string) => (o === "me" ? 0 : o === "unassigned" ? 2 : 1);
  const groups = new Map<string, ActionItem[]>();
  for (const a of items) {
    const owner = a.owner.trim() || "unassigned";
    groups.set(owner, [...(groups.get(owner) ?? []), a]);
  }
  return [...groups].sort(([a], [b]) => rank(a.toLowerCase()) - rank(b.toLowerCase()) || a.localeCompare(b));
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="mt-6">
      <h2 className="mb-2 text-sm font-semibold uppercase tracking-wide text-zinc-500">{title}</h2>
      {children}
    </section>
  );
}

export default function Meeting({ loaderData: d }: Route.ComponentProps) {
  const m = d.meeting!;
  const active = m.status === "recording" || m.status === "processing";
  const { revalidate } = useRevalidator();

  // ponytail: poll while the meeting is still recording/processing instead of filtering StreamEvents.
  useEffect(() => {
    if (!active) return;
    const id = setInterval(revalidate, 5000);
    return () => clearInterval(id);
  }, [active, revalidate]);

  const transcript = d.transcript || d.segments.map((s) => s.text).join("\n");
  const hasNotes = d.summary.length + d.decisions.length + d.actionItems.length > 0;

  return (
    <article>
      <Link to="/meetings" className="text-sm text-zinc-500 hover:underline">
        ← Meetings
      </Link>
      <header className="mt-2 flex flex-wrap items-center gap-3">
        <h1 className="text-xl font-semibold">{m.title || "Untitled meeting"}</h1>
        <Badge status={m.status} />
      </header>
      <p className="text-sm text-zinc-500">
        {dateTime(m.startMs)} · {duration(m.startMs, m.endMs)}
      </p>

      {!hasNotes && (
        <p className="mt-6 text-zinc-500">
          {active ? "Notes appear once the meeting has been processed." : "No notes for this meeting."}
        </p>
      )}
      {!hasNotes && d.noteMd && <pre className="mt-4 whitespace-pre-wrap font-sans">{d.noteMd}</pre>}

      {d.summary.length > 0 && (
        <Section title="Summary">
          <ul className="list-disc space-y-1 pl-5">
            {d.summary.map((s, i) => <li key={i}>{s}</li>)}
          </ul>
        </Section>
      )}

      {d.decisions.length > 0 && (
        <Section title="Decisions">
          <ul className="list-disc space-y-1 pl-5">
            {d.decisions.map((s, i) => <li key={i}>{s}</li>)}
          </ul>
        </Section>
      )}

      {d.actionItems.length > 0 && (
        <Section title="Action items">
          <div className="space-y-4">
            {byOwner(d.actionItems).map(([owner, items]) => (
              <div key={owner}>
                <h3 className="font-medium">{owner === "me" ? "Me" : owner === "unassigned" ? "Unassigned" : owner}</h3>
                <ul className="mt-1 space-y-1">
                  {items.map((a, i) => (
                    <li key={i} className="flex flex-wrap gap-x-2">
                      <span aria-hidden className="text-zinc-400">☐</span>
                      <span>{a.text}</span>
                      {a.due && <span className="text-sm text-zinc-500">due {a.due}</span>}
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </div>
        </Section>
      )}

      <details className="mt-6 rounded border border-zinc-200 dark:border-zinc-800">
        <summary className="cursor-pointer px-3 py-2 font-medium">
          Full transcript{!d.transcript && d.segments.length > 0 && " (live)"}
        </summary>
        <p className="whitespace-pre-wrap border-t border-zinc-200 px-3 py-2 text-sm dark:border-zinc-800">
          {transcript || "No transcript yet."}
        </p>
      </details>
    </article>
  );
}
