import type { AuditEvent } from '../types';
import { formatDateTime, formatTime, roleLabel, roleTone, safeStringify } from '../format';
import { Badge } from './StatusBadge';

const FAILURE_RE = /fail|reject|violation|denied|blocked|timeout|exhausted|invalid/;

function dotClass(ev: AuditEvent): string {
  if (FAILURE_RE.test(ev.action)) return 'rose';
  if (ev.action === 'run.succeeded' || ev.action === 'pr.opened') return 'teal';
  if (ev.actor.startsWith('agent:qa')) return 'teal';
  if (ev.actor.startsWith('human:') || ev.actor.startsWith('admin:')) return 'amber';
  if (ev.actor.startsWith('github:')) return 'amber';
  return '';
}

function payloadSummary(payload: unknown): string {
  if (payload == null) return '';
  if (typeof payload === 'object' && !Array.isArray(payload) && Object.keys(payload as object).length === 0) return '';
  return safeStringify(payload, 240);
}

/** Chronological audit trail with actor badges and compact payloads. */
export function AuditTimeline({ events }: { events: AuditEvent[] }) {
  if (events.length === 0) {
    return (
      <div className="empty" data-testid="audit-timeline">
        <strong>No audit events yet</strong>
        Decisions, agent calls and policy checks are recorded here as the run progresses.
      </div>
    );
  }
  return (
    <ol className="timeline" data-testid="audit-timeline">
      {events.map((ev) => {
        const summary = payloadSummary(ev.payload);
        return (
          <li className="timeline-item" key={ev.id}>
            <span className={`timeline-dot ${dotClass(ev)}`} aria-hidden="true" />
            <div className="timeline-body">
              <div className="timeline-top">
                <Badge tone={roleTone(ev.actor)}>{roleLabel(ev.actor)}</Badge>
                <span className="timeline-action">{ev.action}</span>
                <span className="timeline-time" title={formatDateTime(ev.created_at)}>
                  {formatTime(ev.created_at)}
                </span>
              </div>
              {summary ? <div className="timeline-payload">{summary}</div> : null}
            </div>
          </li>
        );
      })}
    </ol>
  );
}
