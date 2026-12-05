import { Link } from "react-router";
import { client } from "~/lib/client";
import { Badge, dateTime, duration } from "~/lib/ui";
import type { Route } from "./+types/meetings";

export function meta() {
  return [{ title: "Meetings · TheInterface" }];
}

// ponytail: newest 100 only; add before_id paging when the list outgrows it.
export const clientLoader = () => client.listMeetings({ limit: 100 });

export default function Meetings({ loaderData }: Route.ComponentProps) {
  const meetings = loaderData.meetings;
  return (
    <>
      <h1 className="mb-4 text-xl font-semibold">Meetings</h1>
      {meetings.length === 0 && <p className="text-zinc-500">No meetings yet.</p>}
      <ul className="divide-y divide-zinc-200 dark:divide-zinc-800">
        {meetings.map((m) => (
          <li key={String(m.id)}>
            <Link
              to={`/meetings/${m.id}`}
              className="flex items-center gap-3 rounded px-2 py-3 hover:bg-zinc-50 dark:hover:bg-zinc-900"
            >
              <div className="min-w-0 flex-1">
                <div className="truncate font-medium">{m.title || "Untitled meeting"}</div>
                <div className="text-sm text-zinc-500">
                  {dateTime(m.startMs)} · {duration(m.startMs, m.endMs)}
                </div>
              </div>
              <Badge status={m.status} />
            </Link>
          </li>
        ))}
      </ul>
    </>
  );
}
