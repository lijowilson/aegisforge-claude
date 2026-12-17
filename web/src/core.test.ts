import { describe, expect, it } from 'vitest';
import { computePipeline, describeProgress, normalizeStep } from './pipeline';
import {
  elapsedSeconds,
  formatDuration,
  formatPercent,
  formatTokens,
  formatUSD,
  relativeTime,
  roleLabel,
  roleTone,
  safeStringify,
  shortDay,
  shortId,
  shortSha,
  statusLabel,
  statusTone,
  stepLabel,
} from './format';

describe('computePipeline', () => {
  it('marks every stage pending for a queued run', () => {
    const p = computePipeline({ status: 'queued', step: '' });
    expect(p.queued).toBe(true);
    expect(p.activeIndex).toBe(-1);
    expect(Object.values(p.states).every((s) => s === 'pending')).toBe(true);
  });

  it('marks completed stages done and the current stage active while running', () => {
    const p = computePipeline({ status: 'running', step: 'developing' });
    expect(p.states).toEqual({
      sandbox: 'done',
      planning: 'done',
      developing: 'active',
      reviewing: 'pending',
      evaluating: 'pending',
      publishing: 'pending',
    });
    expect(p.activeIndex).toBe(2);
    expect(p.finished).toBe(false);
  });

  it('highlights the QA review stage during reviewing', () => {
    const p = computePipeline({ status: 'running', step: 'reviewing', qa_iterations: 1 });
    expect(p.states.reviewing).toBe('active');
    expect(p.states.developing).toBe('done');
    expect(p.states.publishing).toBe('pending');
  });

  it('treats an unknown or empty step on a running run as the sandbox stage', () => {
    const p = computePipeline({ status: 'running', step: '' });
    expect(p.states.sandbox).toBe('active');
    expect(computePipeline({ status: 'running', step: 'mystery' }).activeIndex).toBe(0);
  });

  it('marks the PR stage as the failure point for publish failures', () => {
    const p = computePipeline({ status: 'failed', step: 'publishing', error_code: 'publish_failed' });
    expect(p.states).toEqual({
      sandbox: 'done',
      planning: 'done',
      developing: 'done',
      reviewing: 'done',
      evaluating: 'done',
      publishing: 'failed',
    });
    expect(p.failedStep).toBe('publishing');
    expect(p.finished).toBe(true);
  });

  it('marks the policy gate failed for a policy violation', () => {
    const p = computePipeline({ status: 'failed', step: 'evaluating', error_code: 'policy_violation' });
    expect(p.states.evaluating).toBe('failed');
    expect(p.states.reviewing).toBe('done');
    expect(p.states.publishing).toBe('pending');
    expect(p.failedStep).toBe('evaluating');
  });

  it('marks the QA stage failed when QA rejects the change', () => {
    const p = computePipeline({ status: 'failed', step: 'reviewing', error_code: 'qa_failed' });
    expect(p.states.reviewing).toBe('failed');
    expect(p.states.developing).toBe('done');
    expect(p.failedStep).toBe('reviewing');
  });

  it('marks all stages done for a succeeded run', () => {
    const p = computePipeline({ status: 'succeeded', step: 'publishing' });
    expect(Object.values(p.states).every((s) => s === 'done')).toBe(true);
    expect(p.activeIndex).toBe(5);
    expect(p.finished).toBe(true);
  });

  it('normalises step names', () => {
    expect(normalizeStep('planning')).toBe('planning');
    expect(normalizeStep('bogus')).toBeNull();
  });
});

describe('describeProgress', () => {
  it('describes running, failed, queued and succeeded runs', () => {
    expect(describeProgress({ status: 'running', step: 'planning' })).toContain('Plan');
    expect(describeProgress({ status: 'running', step: 'planning' })).toContain('Architect');
    expect(describeProgress({ status: 'failed', step: 'evaluating', error_code: 'policy_violation' })).toBe(
      'Failed at Policy gate (policy_violation)',
    );
    expect(describeProgress({ status: 'queued', step: '' })).toContain('Queued');
    expect(describeProgress({ status: 'succeeded', step: 'publishing' })).toContain('human review');
  });

  it('reports QA iteration numbers while developing or reviewing', () => {
    expect(describeProgress({ status: 'running', step: 'reviewing', qa_iterations: 1 })).toContain('QA iteration 2');
    expect(describeProgress({ status: 'running', step: 'planning', qa_iterations: 1 })).not.toContain('QA iteration');
  });
});

describe('format helpers', () => {
  it('formats USD amounts', () => {
    expect(formatUSD(0)).toBe('$0.00');
    expect(formatUSD(0.42)).toBe('$0.42');
    expect(formatUSD(0.0042)).toBe('$0.0042');
    expect(formatUSD(12.5)).toBe('$12.50');
    expect(formatUSD(null)).toBe('$0.00');
  });

  it('formats token counts compactly', () => {
    expect(formatTokens(999)).toBe('999');
    expect(formatTokens(1234)).toBe('1.2k');
    expect(formatTokens(12345)).toBe('12k');
    expect(formatTokens(1_500_000)).toBe('1.5M');
  });

  it('formats durations', () => {
    expect(formatDuration(45)).toBe('45s');
    expect(formatDuration(125)).toBe('2m 5s');
    expect(formatDuration(120)).toBe('2m');
    expect(formatDuration(3600)).toBe('1h 0m');
    expect(formatDuration(null)).toBe('—');
    expect(formatDuration(-1)).toBe('—');
  });

  it('computes elapsed seconds', () => {
    const start = '2026-12-18T10:00:00.000Z';
    expect(elapsedSeconds(start, '2026-12-18T10:01:30.000Z')).toBe(90);
    expect(elapsedSeconds(start, null, Date.parse('2026-12-18T10:00:10.000Z'))).toBe(10);
    expect(elapsedSeconds(null)).toBeNull();
    expect(elapsedSeconds('not-a-date')).toBeNull();
  });

  it('formats ids, shas and days', () => {
    expect(shortId('11111111-2222-3333-4444-555555555555')).toBe('11111111');
    expect(shortId('short')).toBe('short');
    expect(shortId(null)).toBe('—');
    expect(shortSha('1049f54372a781035d2b65d3708e6deb29d3c311')).toBe('1049f54372');
    expect(shortDay('2026-12-08')).toBe('Dec 8');
  });

  it('formats relative time', () => {
    const now = Date.parse('2026-12-18T10:00:00.000Z');
    expect(relativeTime('2026-12-18T09:59:58.000Z', now)).toBe('just now');
    expect(relativeTime('2026-12-18T09:59:30.000Z', now)).toBe('30s ago');
    expect(relativeTime('2026-12-18T09:55:00.000Z', now)).toBe('5m ago');
    expect(relativeTime('2026-12-18T08:00:00.000Z', now)).toBe('2h ago');
    expect(relativeTime('2026-12-16T10:00:00.000Z', now)).toBe('2d ago');
    expect(relativeTime(null, now)).toBe('—');
  });

  it('maps statuses and steps to labels and badge tones', () => {
    expect(statusLabel('pr_opened')).toBe('PR opened');
    expect(statusLabel('weird')).toBe('weird');
    expect(statusTone('running')).toBe('info');
    expect(statusTone('succeeded')).toBe('success');
    expect(statusTone('failed')).toBe('danger');
    expect(statusTone('unknown')).toBe('muted');
    expect(stepLabel('reviewing')).toBe('Reviewing');
    expect(stepLabel('')).toBe('Not started');
  });

  it('maps audit actors to labels and tones', () => {
    expect(roleLabel('agent:architect')).toBe('architect');
    expect(roleLabel('human:alice')).toBe('human · alice');
    expect(roleLabel('github:bot')).toBe('github · bot');
    expect(roleTone('agent:developer')).toBe('info');
    expect(roleTone('human:alice')).toBe('warn');
  });

  it('formats percentages and safely stringifies payloads', () => {
    expect(formatPercent(5, 10)).toBe(50);
    expect(formatPercent(20, 10)).toBe(100);
    expect(formatPercent(1, 0)).toBe(0);
    expect(safeStringify({ a: 1 }, 100)).toBe('{"a":1}');
    expect(safeStringify('x'.repeat(20), 5)).toBe('xxxxx…');
    expect(safeStringify(null)).toBe('');
  });
});
