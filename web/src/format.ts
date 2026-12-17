// Small pure formatting helpers shared by the console pages.

export function formatUSD(n: number | null | undefined, digits = 2): string {
  const v = Number.isFinite(n ?? NaN) ? (n as number) : 0;
  if (v === 0) return '$0.00';
  if (Math.abs(v) < 0.01) return `$${v.toFixed(4)}`;
  return `$${v.toFixed(digits)}`;
}

export function formatTokens(n: number | null | undefined): string {
  const v = n ?? 0;
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1)}M`;
  if (v >= 10_000) return `${(v / 1_000).toFixed(0)}k`;
  if (v >= 1_000) return `${(v / 1_000).toFixed(1)}k`;
  return String(v);
}

export function formatDuration(seconds: number | null | undefined): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds < 0) return '—';
  const s = Math.round(seconds);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  const rem = s % 60;
  if (m < 60) return rem ? `${m}m ${rem}s` : `${m}m`;
  const h = Math.floor(m / 60);
  return `${h}h ${m % 60}m`;
}

export function elapsedSeconds(start?: string | null, end?: string | null, now: number = Date.now()): number | null {
  if (!start) return null;
  const s = Date.parse(start);
  if (Number.isNaN(s)) return null;
  const e = end ? Date.parse(end) : now;
  if (Number.isNaN(e)) return null;
  return Math.max(0, (e - s) / 1000);
}

export function formatTime(iso?: string | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '—';
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
}

export function formatDateTime(iso?: string | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '—';
  return `${d.toLocaleDateString([], { month: 'short', day: 'numeric' })} ${formatTime(iso)}`;
}

export function relativeTime(iso?: string | null, now: number = Date.now()): string {
  if (!iso) return '—';
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return '—';
  const diff = Math.max(0, Math.round((now - t) / 1000));
  if (diff < 5) return 'just now';
  if (diff < 60) return `${diff}s ago`;
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
  return `${Math.floor(diff / 86400)}d ago`;
}

export function shortId(id?: string | null, len = 8): string {
  if (!id) return '—';
  return id.length > len ? id.slice(0, len) : id;
}

export function shortSha(sha?: string | null): string {
  if (!sha) return '—';
  return sha.length > 10 ? sha.slice(0, 10) : sha;
}

export function shortDay(day: string): string {
  // "2026-12-08" → "Dec 8"
  const parts = day.split('-');
  if (parts.length !== 3) return day;
  const d = new Date(Date.UTC(Number(parts[0]), Number(parts[1]) - 1, Number(parts[2])));
  return d.toLocaleDateString('en-US', { month: 'short', day: 'numeric', timeZone: 'UTC' });
}

const STEP_LABELS: Record<string, string> = {
  sandbox: 'Sandbox',
  planning: 'Planning',
  developing: 'Developing',
  reviewing: 'Reviewing',
  evaluating: 'Evaluating policy',
  publishing: 'Publishing PR',
};

export function stepLabel(step?: string | null): string {
  if (!step) return 'Not started';
  return STEP_LABELS[step] ?? step;
}

const STATUS_LABELS: Record<string, string> = {
  queued: 'Queued',
  running: 'Running',
  pr_opened: 'PR opened',
  succeeded: 'Succeeded',
  failed: 'Failed',
  cancelled: 'Cancelled',
  rejected: 'Rejected',
};

export function statusLabel(status?: string | null): string {
  if (!status) return 'Unknown';
  return STATUS_LABELS[status] ?? status;
}

export type BadgeTone = 'success' | 'info' | 'warn' | 'danger' | 'muted' | 'accent';

export function statusTone(status?: string | null): BadgeTone {
  switch (status) {
    case 'running':
      return 'info';
    case 'queued':
      return 'accent';
    case 'succeeded':
    case 'pr_opened':
      return 'success';
    case 'failed':
      return 'danger';
    case 'rejected':
      return 'warn';
    default:
      return 'muted';
  }
}

/** Turns an audit actor string into a readable role tag. */
export function roleLabel(actor: string): string {
  if (actor.startsWith('agent:')) return actor.slice('agent:'.length);
  if (actor.startsWith('human:')) return `human · ${actor.slice('human:'.length)}`;
  if (actor.startsWith('admin:')) return `admin · ${actor.slice('admin:'.length)}`;
  if (actor.startsWith('github:')) return `github · ${actor.slice('github:'.length)}`;
  return actor;
}

export function roleTone(actor: string): BadgeTone {
  if (actor.startsWith('agent:architect')) return 'accent';
  if (actor.startsWith('agent:developer')) return 'info';
  if (actor.startsWith('agent:qa')) return 'success';
  if (actor.startsWith('human:')) return 'warn';
  if (actor.startsWith('admin:')) return 'warn';
  return 'muted';
}

export function formatPercent(used: number, total: number): number {
  if (!total || total <= 0) return 0;
  return Math.min(100, Math.max(0, (used / total) * 100));
}

export function safeStringify(value: unknown, max = 200): string {
  if (value == null) return '';
  let text: string;
  try {
    text = typeof value === 'string' ? value : JSON.stringify(value);
  } catch {
    text = String(value);
  }
  return text.length > max ? `${text.slice(0, max)}…` : text;
}
