import { client } from "~/lib/client";
import { Badge, dateTime, isBookmark } from "~/lib/ui";
import type { Route } from "./+types/commands";

export function meta() {
  return [{ title: "Commands · TheInterface" }];
}

// ponytail: newest 200 only; add before_id paging when needed.
export const clientLoader = () => client.listCommands({ limit: 200 });

export default function Commands({ loaderData }: Route.ComponentProps) {
  const commands = loaderData.commands;
  return (
    <>
      <h1 className="mb-4 text-xl font-semibold">Commands</h1>
      {commands.length === 0 && <p className="text-zinc-500">No commands yet.</p>}
      <ul className="divide-y divide-zinc-200 dark:divide-zinc-800">
        {commands.map((c) => (
          <li key={String(c.id)} className="flex items-center gap-3 py-2">
            <time className="w-36 shrink-0 text-sm text-zinc-500">{dateTime(c.tsMs)}</time>
            <span className="min-w-0 flex-1">
              {isBookmark(c.text) ? (
                <span className="font-medium text-amber-700 dark:text-amber-400">Bookmark</span>
              ) : (
                c.text
              )}
            </span>
            <Badge status={c.status} />
          </li>
        ))}
      </ul>
    </>
  );
}
