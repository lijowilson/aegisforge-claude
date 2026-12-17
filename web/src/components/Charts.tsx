import {
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  ComposedChart,
  Legend,
  Line,
  Pie,
  PieChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import type { DailyStat, RoleStats, StatusCount, ToolStat } from '../types';
import { formatDuration, formatTokens, formatUSD, shortDay, statusLabel } from '../format';

const COLORS = {
  indigo: '#6b8afd',
  teal: '#2dd4bf',
  amber: '#fbbf24',
  rose: '#fb7185',
  sky: '#38bdf8',
  violet: '#a78bfa',
  grid: '#1c2742',
  axis: '#6b7d9e',
};

const STATUS_COLORS: Record<string, string> = {
  queued: COLORS.sky,
  running: COLORS.indigo,
  pr_opened: COLORS.teal,
  failed: COLORS.rose,
  rejected: COLORS.amber,
  cancelled: '#94a3b8',
};

interface TooltipRow {
  name?: string;
  value?: number | string;
  color?: string;
  dataKey?: string | number;
  payload?: Record<string, unknown>;
}

function ChartTooltip({ active, payload, label }: { active?: boolean; payload?: TooltipRow[]; label?: string | number }) {
  if (!active || !payload || payload.length === 0) return null;
  return (
    <div className="chart-tooltip">
      {label !== undefined ? <div className="chart-tooltip-title">{String(label)}</div> : null}
      {payload.map((row) => (
        <div className="chart-tooltip-row" key={String(row.dataKey ?? row.name)}>
          <span>{String(row.name ?? '')}</span>
          <strong style={{ color: row.color }}>{typeof row.value === 'number' ? row.value.toLocaleString() : String(row.value ?? '')}</strong>
        </div>
      ))}
    </div>
  );
}

const axisTick = { fill: COLORS.axis, fontSize: 11 };

/** Composed chart: runs started/failed per day (bars) and spend (line). */
export function DailyTrendChart({ data }: { data: DailyStat[] }) {
  const rows = data.map((d) => ({
    day: shortDay(d.day),
    fullDay: d.day,
    'Runs started': d.runs_started,
    'Runs failed': d.runs_failed,
    'Spend (USD)': Number(d.spend_usd.toFixed(4)),
    'Model calls': d.model_calls,
  }));
  return (
    <div className="chart-box tall" data-testid="daily-trend-chart">
      <ResponsiveContainer width="100%" height="100%">
        <ComposedChart data={rows} margin={{ top: 8, right: 6, left: -16, bottom: 0 }}>
          <CartesianGrid stroke={COLORS.grid} strokeDasharray="3 3" vertical={false} />
          <XAxis dataKey="day" tick={axisTick} tickLine={false} axisLine={{ stroke: COLORS.grid }} interval="preserveStartEnd" minTickGap={16} />
          <YAxis yAxisId="runs" allowDecimals={false} tick={axisTick} tickLine={false} axisLine={false} width={46} />
          <YAxis yAxisId="spend" orientation="right" tick={axisTick} tickLine={false} axisLine={false} width={52} tickFormatter={(v: number) => `$${v}`} />
          <Tooltip
            content={({ active, payload, label }) => {
              const row = payload?.[0]?.payload as Record<string, unknown> | undefined;
              if (!active || !row) return null;
              return (
                <div className="chart-tooltip">
                  <div className="chart-tooltip-title">{String(label)}</div>
                  <div className="chart-tooltip-row">
                    <span>Runs started</span>
                    <strong>{String(row['Runs started'])}</strong>
                  </div>
                  <div className="chart-tooltip-row">
                    <span>Runs failed</span>
                    <strong>{String(row['Runs failed'])}</strong>
                  </div>
                  <div className="chart-tooltip-row">
                    <span>Model calls</span>
                    <strong>{String(row['Model calls'])}</strong>
                  </div>
                  <div className="chart-tooltip-row">
                    <span>Spend</span>
                    <strong>{formatUSD(Number(row['Spend (USD)']))}</strong>
                  </div>
                </div>
              );
            }}
          />
          <Legend wrapperStyle={{ fontSize: 12 }} iconType="circle" iconSize={8} />
          <Bar yAxisId="runs" dataKey="Runs started" fill={COLORS.indigo} radius={[4, 4, 0, 0]} maxBarSize={18} />
          <Bar yAxisId="runs" dataKey="Runs failed" fill={COLORS.rose} radius={[4, 4, 0, 0]} maxBarSize={18} />
          <Line yAxisId="spend" type="monotone" dataKey="Spend (USD)" stroke={COLORS.teal} strokeWidth={2} dot={false} activeDot={{ r: 4 }} />
        </ComposedChart>
      </ResponsiveContainer>
    </div>
  );
}

/** Donut of task statuses with a legend carrying exact counts. */
export function TaskStatusChart({ statuses }: { statuses: StatusCount[] }) {
  const rows = statuses.filter((s) => s.count > 0).map((s) => ({ name: s.status, value: s.count }));
  const total = rows.reduce((acc, r) => acc + r.value, 0);
  if (total === 0) {
    return (
      <div className="empty" data-testid="task-status-empty">
        <strong>No tasks yet</strong>
        Tasks appear here once an issue is submitted.
      </div>
    );
  }
  return (
    <div data-testid="task-status-chart">
      <div className="chart-box" style={{ position: 'relative', height: 190 }}>
        <ResponsiveContainer width="100%" height="100%">
          <PieChart>
            <Pie data={rows} dataKey="value" nameKey="name" innerRadius={54} outerRadius={80} paddingAngle={3} stroke="none">
              {rows.map((r) => (
                <Cell key={r.name} fill={STATUS_COLORS[r.name] ?? COLORS.violet} />
              ))}
            </Pie>
            <Tooltip
              content={({ active, payload }) => {
                const row = payload?.[0];
                if (!active || !row) return null;
                return (
                  <div className="chart-tooltip">
                    <div className="chart-tooltip-row">
                      <span>{statusLabel(String(row.name))}</span>
                      <strong>{String(row.value)}</strong>
                    </div>
                  </div>
                );
              }}
            />
          </PieChart>
        </ResponsiveContainer>
        <div
          style={{
            position: 'absolute',
            inset: 0,
            display: 'grid',
            placeItems: 'center',
            pointerEvents: 'none',
          }}
        >
          <div style={{ textAlign: 'center' }}>
            <div style={{ fontSize: 24, fontWeight: 700, fontVariantNumeric: 'tabular-nums' }}>{total}</div>
            <div style={{ fontSize: 11, color: 'var(--faint)', textTransform: 'uppercase', letterSpacing: '0.08em' }}>tasks</div>
          </div>
        </div>
      </div>
      <div className="legend-list" role="list" aria-label="Task status legend">
        {statuses.map((s) => (
          <span className="legend-item" role="listitem" key={s.status}>
            <span className="legend-swatch" style={{ background: STATUS_COLORS[s.status] ?? COLORS.violet }} />
            {statusLabel(s.status)}
            <strong style={{ color: 'var(--text)' }}>{s.count}</strong>
          </span>
        ))}
      </div>
    </div>
  );
}

/** Grouped bars of model calls and tool calls per agent role. */
export function RoleActivityChart({ roles }: { roles: RoleStats[] }) {
  const rows = roles.map((r) => ({
    role: r.role,
    'Model calls': r.model_calls,
    'Tool calls': r.tool_calls,
    prompt_tokens: r.prompt_tokens,
    completion_tokens: r.completion_tokens,
    cost_usd: r.cost_usd,
    avg_duration_ms: r.avg_duration_ms,
    tool_denials: r.tool_denials,
  }));
  return (
    <div className="chart-box" data-testid="role-activity-chart">
      <ResponsiveContainer width="100%" height="100%">
        <BarChart data={rows} margin={{ top: 8, right: 6, left: -20, bottom: 0 }}>
          <CartesianGrid stroke={COLORS.grid} strokeDasharray="3 3" vertical={false} />
          <XAxis dataKey="role" tick={axisTick} tickLine={false} axisLine={{ stroke: COLORS.grid }} />
          <YAxis
            allowDecimals={false}
            tick={axisTick}
            tickLine={false}
            axisLine={false}
            width={44}
            tickCount={5}
            tickFormatter={(v: number) => String(Math.round(v))}
          />
          <Tooltip
            content={({ active, payload }) => {
              const row = payload?.[0]?.payload as
                | { role: string; prompt_tokens: number; completion_tokens: number; cost_usd: number; avg_duration_ms: number; tool_denials: number }
                | undefined;
              if (!active || !row) return null;
              return (
                <div className="chart-tooltip">
                  <div className="chart-tooltip-title" style={{ textTransform: 'capitalize' }}>
                    {row.role}
                  </div>
                  <div className="chart-tooltip-row">
                    <span>Tokens (prompt / completion)</span>
                    <strong>
                      {formatTokens(row.prompt_tokens)} / {formatTokens(row.completion_tokens)}
                    </strong>
                  </div>
                  <div className="chart-tooltip-row">
                    <span>Cost</span>
                    <strong>{formatUSD(row.cost_usd)}</strong>
                  </div>
                  <div className="chart-tooltip-row">
                    <span>Avg duration</span>
                    <strong>{formatDuration(row.avg_duration_ms / 1000)}</strong>
                  </div>
                  <div className="chart-tooltip-row">
                    <span>Tool denials</span>
                    <strong>{row.tool_denials}</strong>
                  </div>
                </div>
              );
            }}
          />
          <Legend wrapperStyle={{ fontSize: 12 }} iconType="circle" iconSize={8} />
          <Bar dataKey="Model calls" fill={COLORS.indigo} radius={[4, 4, 0, 0]} maxBarSize={34} />
          <Bar dataKey="Tool calls" fill={COLORS.teal} radius={[4, 4, 0, 0]} maxBarSize={34} />
        </BarChart>
      </ResponsiveContainer>
    </div>
  );
}

/** Horizontal bars of tool calls, with denials highlighted. */
export function ToolUsageChart({ tools }: { tools: ToolStat[] }) {
  const rows = tools.map((t) => ({ tool: t.tool, Calls: t.calls, Denied: t.denied }));
  if (rows.length === 0) {
    return (
      <div className="empty" data-testid="tool-usage-empty">
        <strong>No tool calls yet</strong>
        Broker-validated tool activity will appear here.
      </div>
    );
  }
  return (
    <div style={{ width: '100%', height: Math.max(130, rows.length * 34 + 34) }} data-testid="tool-usage-chart">
      <ResponsiveContainer width="100%" height="100%">
        <BarChart data={rows} layout="vertical" margin={{ top: 4, right: 14, left: 4, bottom: 0 }}>
          <CartesianGrid stroke={COLORS.grid} strokeDasharray="3 3" horizontal={false} />
          <XAxis type="number" allowDecimals={false} tick={axisTick} tickLine={false} axisLine={{ stroke: COLORS.grid }} />
          <YAxis type="category" dataKey="tool" tick={{ ...axisTick, fontSize: 11.5 }} tickLine={false} axisLine={false} width={96} />
          <Tooltip content={<ChartTooltip />} cursor={{ fill: 'rgba(124,156,255,0.06)' }} />
          <Legend wrapperStyle={{ fontSize: 12 }} iconType="circle" iconSize={8} />
          <Bar dataKey="Calls" stackId="a" fill={COLORS.sky} radius={[0, 0, 0, 0]} barSize={12} />
          <Bar dataKey="Denied" stackId="a" fill={COLORS.rose} radius={[0, 4, 4, 0]} barSize={12} />
        </BarChart>
      </ResponsiveContainer>
    </div>
  );
}
