import type { ReactNode } from 'react';

export type StatAccent = 'indigo' | 'teal' | 'amber' | 'rose' | 'sky' | 'violet';

export function StatCard({
  label,
  value,
  sub,
  accent = 'indigo',
  spark,
}: {
  label: string;
  value: ReactNode;
  sub?: ReactNode;
  accent?: StatAccent;
  spark?: ReactNode;
}) {
  return (
    <div className={`stat-card accent-${accent}`}>
      <div className="stat-label">{label}</div>
      <div className="stat-value">{value}</div>
      {sub ? <div className="stat-sub">{sub}</div> : null}
      {spark ? <div className="stat-spark">{spark}</div> : null}
    </div>
  );
}
