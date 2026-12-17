// Maps a run's status/step/error onto the visual agent pipeline.

export type StepKey = 'sandbox' | 'planning' | 'developing' | 'reviewing' | 'evaluating' | 'publishing';
export type NodeState = 'done' | 'active' | 'pending' | 'failed';

export interface PipelineStage {
  key: StepKey;
  label: string;
  agent: string;
  description: string;
}

export const PIPELINE: PipelineStage[] = [
  { key: 'sandbox', label: 'Sandbox', agent: 'Go control plane', description: 'Fresh offline container seeded from the pinned base commit' },
  { key: 'planning', label: 'Plan', agent: 'Architect', description: 'Explore the repository and produce an implementation plan' },
  { key: 'developing', label: 'Develop', agent: 'Developer', description: 'Write scoped code and tests through the Go tool broker' },
  { key: 'reviewing', label: 'Review', agent: 'QA', description: 'Run allowlisted tests and judge against acceptance criteria' },
  { key: 'evaluating', label: 'Policy gate', agent: 'Go control plane', description: 'Protected paths, allowed paths, change limits and binary checks' },
  { key: 'publishing', label: 'Pull request', agent: 'Go control plane', description: 'Open a scoped PR labelled needs-human-review for a human to merge' },
];

const ORDER: StepKey[] = PIPELINE.map((s) => s.key);

export interface PipelineState {
  states: Record<StepKey, NodeState>;
  activeIndex: number;
  failedStep?: StepKey;
  queued: boolean;
  finished: boolean;
}

function emptyStates(): Record<StepKey, NodeState> {
  return { sandbox: 'pending', planning: 'pending', developing: 'pending', reviewing: 'pending', evaluating: 'pending', publishing: 'pending' };
}

/** Normalises the backend step name onto the pipeline order. */
export function normalizeStep(step: string): StepKey | null {
  const s = step as StepKey;
  return ORDER.includes(s) ? s : null;
}

export function computePipeline(run: { status: string; step: string; error_code?: string | null; qa_iterations?: number }): PipelineState {
  const states = emptyStates();

  if (run.status === 'succeeded') {
    for (const k of ORDER) states[k] = 'done';
    return { states, activeIndex: ORDER.length - 1, queued: false, finished: true };
  }

  if (run.status === 'failed' || run.status === 'cancelled') {
    // The engine records the step it was executing when it failed; fall back
    // to the sandbox/start for very early failures.
    const failedStep: StepKey = normalizeStep(run.step) ?? 'sandbox';
    const idx = ORDER.indexOf(failedStep);
    ORDER.forEach((k, i) => {
      states[k] = i < idx ? 'done' : i === idx ? 'failed' : 'pending';
    });
    return { states, activeIndex: idx, failedStep, queued: false, finished: true };
  }

  if (run.status === 'queued') {
    return { states, activeIndex: -1, queued: true, finished: false };
  }

  // Running (or any other active state): the current step is active.
  const activeStep = normalizeStep(run.step) ?? 'sandbox';
  const idx = ORDER.indexOf(activeStep);
  ORDER.forEach((k, i) => {
    states[k] = i < idx ? 'done' : i === idx ? 'active' : 'pending';
  });
  return { states, activeIndex: idx, queued: false, finished: false };
}

/** Human-readable label for the current pipeline position. */
export function describeProgress(run: { status: string; step: string; error_code?: string | null; qa_iterations?: number }): string {
  const p = computePipeline(run);
  if (run.status === 'succeeded') return 'Completed — pull request opened for human review';
  if (run.status === 'failed') {
    const stage = p.failedStep ? PIPELINE[ORDER.indexOf(p.failedStep)] : null;
    return `Failed at ${stage?.label ?? 'start'}${run.error_code ? ` (${run.error_code})` : ''}`;
  }
  if (run.status === 'queued') return 'Queued — waiting for a worker';
  if (run.status === 'cancelled') return 'Cancelled';
  const stage = PIPELINE[p.activeIndex];
  const inBuildLoop = p.activeIndex >= ORDER.indexOf('developing') && p.activeIndex <= ORDER.indexOf('reviewing');
  const it = run.qa_iterations && inBuildLoop ? ` · QA iteration ${run.qa_iterations + 1}` : '';
  return `Running: ${stage.label} — ${stage.agent}${it}`;
}
