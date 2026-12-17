// Wire types mirroring the Go control-plane JSON API.

export interface StatusCount {
  status: string;
  count: number;
}

export interface DailyStat {
  day: string;
  runs_started: number;
  runs_succeeded: number;
  runs_failed: number;
  model_calls: number;
  tool_calls: number;
  spend_usd: number;
}

export interface ToolStat {
  tool: string;
  calls: number;
  denied: number;
}

export interface RoleStats {
  role: string;
  model_calls: number;
  prompt_tokens: number;
  completion_tokens: number;
  cost_usd: number;
  avg_duration_ms: number;
  tool_calls: number;
  tool_denials: number;
}

export interface RunListItem {
  id: string;
  task_id: string;
  status: string;
  step: string;
  attempt: number;
  repo: string;
  issue_number: number;
  issue_title: string;
  issue_url: string;
  requested_by: string;
  base_ref: string;
  task_status: string;
  spend_usd: number;
  budget_usd: number;
  model_calls: number;
  max_model_calls: number;
  prompt_tokens: number;
  completion_tokens: number;
  qa_iterations: number;
  branch_name?: string | null;
  pr_number?: number | null;
  pr_url?: string | null;
  head_sha?: string | null;
  error_code?: string | null;
  error_message?: string | null;
  started_at?: string | null;
  finished_at?: string | null;
  created_at: string;
}

export interface TodayStats {
  day: string;
  runs_started: number;
  runs_succeeded: number;
  runs_failed: number;
  model_calls: number;
  tool_calls: number;
  spend_usd: number;
  daily_budget_usd: number;
  budget_remaining_usd: number;
}

export interface Overview {
  generated_at: string;
  github_mode: string;
  model_provider: string;
  counts: {
    tasks_by_status: StatusCount[];
    runs_by_status: StatusCount[];
  };
  today: TodayStats;
  active_runs: RunListItem[];
  recent_runs: RunListItem[];
  daily: DailyStat[];
  roles: RoleStats[];
  tools: ToolStat[];
}

export interface Artifact {
  kind: string;
  iteration: number;
  created_at: string;
  content?: unknown;
}

export interface RecentTool {
  id: number;
  role: string;
  tool: string;
  arguments: unknown;
  ok: boolean;
  error_code?: string;
  exit_code?: number | null;
  duration_ms: number;
  output_bytes: number;
  created_at: string;
}

export interface AgentActivity {
  model_calls_by_role: RoleStats[];
  recent_tools: RecentTool[];
}

export interface RunDTO {
  id: string;
  task_id: string;
  attempt: number;
  status: string;
  step: string;
  base_sha: string;
  sandbox_id?: string | null;
  branch_name?: string | null;
  budget_usd: number;
  spent_usd: number;
  max_model_calls: number;
  model_calls: number;
  prompt_tokens: number;
  completion_tokens: number;
  qa_iterations: number;
  error_code?: string | null;
  error_message?: string | null;
  started_at?: string | null;
  finished_at?: string | null;
  created_at: string;
}

export interface TaskDTO {
  id: string;
  repo: string;
  issue_number: number;
  issue_title: string;
  issue_url: string;
  requested_by: string;
  source: string;
  base_ref: string;
  base_sha: string;
  status: string;
  status_reason: string;
  pr_number?: number | null;
  pr_url?: string | null;
  head_sha?: string | null;
  created_at: string;
  updated_at: string;
}

export interface RunDetail {
  run: RunDTO;
  task?: TaskDTO;
  artifacts: Artifact[];
  agent_activity: AgentActivity;
}

export interface AuditEvent {
  id: number;
  run_id?: string | null;
  task_id?: string | null;
  actor: string;
  action: string;
  payload: unknown;
  created_at: string;
}

export interface SessionInfo {
  authenticated: boolean;
  auth_type?: 'session' | 'token';
  username?: string;
  csrf_token?: string;
  expires_at?: string;
}

export interface Repo {
  id: number;
  full_name: string;
  enabled: boolean;
  trigger_label: string;
  default_branch: string;
  created_at: string;
  updated_at: string;
}

export interface ReposResponse {
  repos: Repo[];
  github_mode: string;
  default_trigger_label: string;
}

export interface ModelSettingsView {
  provider: string;
  base_url: string;
  models: Record<string, string>;
  api_key_configured: boolean;
  api_key_last4?: string;
  source: 'environment' | 'database' | string;
  updated_at?: string;
  updated_by?: string;
  available_providers: string[];
}

export interface UpdateModelPayload {
  provider: string;
  base_url: string;
  models: Record<string, string>;
  api_key?: string;
}

/** Structured artifact payloads recorded by the workflow engine. */
export interface PlanContent {
  summary: string;
  approach: string;
  acceptance_criteria: string[];
  planned_files: string[];
  test_plan: string[];
  risk: string;
}

export interface DeveloperResultContent {
  summary: string;
  files_changed: string[];
  notes?: string;
}

export interface QAReportContent {
  verdict: string;
  summary: string;
  checks?: { name: string; status: string; details: string }[];
  findings?: string[];
  tests_run?: { argv: string[]; exit_code: number; summary: string }[];
}

export interface PolicyReportContent {
  report: {
    passed: boolean;
    violations: string[];
    files_changed: number;
    lines_changed: number;
    files: string[];
  };
  changes?: { path: string; status: string; size: number; added_lines: number; deleted_lines: number }[];
}

export interface PRContent {
  number: number;
  url: string;
  head_sha: string;
  branch: string;
  already_existed?: boolean;
}
