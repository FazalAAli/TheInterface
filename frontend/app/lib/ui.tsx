// Shared formatting + small UI bits. int64 fields arrive as bigint (protobuf-es v2).

export const time = (ms: bigint | number) =>
  new Date(Number(ms)).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });

export const dateTime = (ms: bigint | number) =>
  new Date(Number(ms)).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });

export function duration(startMs: bigint, endMs: bigint) {
  const end = endMs ? Number(endMs) : Date.now();
  const min = Math.max(0, Math.round((end - Number(startMs)) / 60000));
  return min < 60 ? `${min} min` : `${Math.floor(min / 60)} h ${min % 60} min`;
}

export function ago(ms: bigint | number) {
  if (!ms) return "never";
  const s = Math.max(0, Math.round((Date.now() - Number(ms)) / 1000));
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  return dateTime(ms);
}

const tones: Record<string, string> = {
  done: "bg-emerald-100 text-emerald-800 dark:bg-emerald-900/50 dark:text-emerald-200",
  heard: "bg-sky-100 text-sky-800 dark:bg-sky-900/50 dark:text-sky-200",
  recording: "bg-red-100 text-red-800 dark:bg-red-900/50 dark:text-red-200",
  processing: "bg-amber-100 text-amber-800 dark:bg-amber-900/50 dark:text-amber-200",
  failed: "bg-red-100 text-red-800 dark:bg-red-900/50 dark:text-red-200",
};
const labels: Record<string, string> = { processing: "in progress", noop: "no action" };

export function Badge({ status }: { status: string }) {
  return (
    <span
      className={`inline-block rounded-full px-2 py-0.5 text-xs font-medium ${
        tones[status] ?? "bg-zinc-100 text-zinc-700 dark:bg-zinc-800 dark:text-zinc-300"
      }`}
    >
      {labels[status] ?? status}
    </span>
  );
}

export const isBookmark = (text: string) => text === "[bookmark]";
