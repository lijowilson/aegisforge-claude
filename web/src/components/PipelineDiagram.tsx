import { Fragment } from 'react';
import { PIPELINE, computePipeline, type NodeState } from '../pipeline';

export interface PipelineRun {
  status: string;
  step: string;
  error_code?: string | null;
  qa_iterations?: number;
}

/**
 * Horizontal diagram of the agent workflow with the current stage highlighted:
 * Sandbox → Architect (Plan) → Developer → QA Review → Policy gate → PR.
 */
export function PipelineDiagram({ run, compact = false }: { run: PipelineRun; compact?: boolean }) {
  const p = computePipeline(run);
  const iterations = run.qa_iterations ?? 0;

  return (
    <div className={`pipeline${compact ? ' compact' : ''}`} role="list" aria-label="Agent pipeline">
      {PIPELINE.map((stage, i) => {
        const state: NodeState = p.states[stage.key];
        const glyph = state === 'done' ? '✓' : state === 'failed' ? '✕' : state === 'active' ? '●' : String(i + 1);
        const stateLabel =
          state === 'done' ? 'completed' : state === 'failed' ? 'failed' : state === 'active' ? 'in progress' : 'pending';
        return (
          <Fragment key={stage.key}>
            {i > 0 ? <div className={`pipeline-connector${state === 'pending' ? ' pending' : ''}`} aria-hidden="true" /> : null}
            <div
              role="listitem"
              className={`pipeline-node ${state}`}
              data-state={state}
              data-step={stage.key}
              title={`${stage.label} (${stage.agent}) — ${stateLabel}. ${stage.description}`}
            >
              <div className="pipeline-dot" aria-hidden="true">
                {glyph}
              </div>
              <div className="pipeline-text">
                <div className="pipeline-label">{stage.label}</div>
                <div className="pipeline-agent">{stage.agent}</div>
              </div>
              {stage.key === 'reviewing' && iterations > 0 ? <span className="pipeline-meta">QA ×{iterations}</span> : null}
            </div>
          </Fragment>
        );
      })}
    </div>
  );
}
