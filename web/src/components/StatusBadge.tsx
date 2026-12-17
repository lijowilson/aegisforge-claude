import type { ReactNode } from 'react';
import { statusLabel, statusTone, type BadgeTone } from '../format';

export function Badge({ tone, children, noDot = false }: { tone: BadgeTone; children: ReactNode; noDot?: boolean }) {
  return <span className={`badge ${tone}${noDot ? ' no-dot' : ''}`}>{children}</span>;
}

export function StatusBadge({ status }: { status?: string | null }) {
  return <Badge tone={statusTone(status)}>{statusLabel(status)}</Badge>;
}

export function LivePill({ label = 'Live', intervalLabel = '3s' }: { label?: string; intervalLabel?: string }) {
  return (
    <span className="live-pill" title={`Auto-refreshing every ${intervalLabel}`}>
      <span className="live-dot" aria-hidden="true" />
      {label} · {intervalLabel}
    </span>
  );
}
