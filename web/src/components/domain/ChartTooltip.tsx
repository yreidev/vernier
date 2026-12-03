export interface ChartTooltipItem {
  name?: string;
  value?: number | string;
  color?: string;
  dataKey?: string | number;
}

export interface ChartTooltipProps {
  active?: boolean;
  label?: string;
  payload?: ChartTooltipItem[];
  valueFormatter?: (value: number, dataKey: string) => string;
}

export function ChartTooltip({
  active,
  label,
  payload,
  valueFormatter,
}: ChartTooltipProps) {
  if (!active || !payload || payload.length === 0) return null;

  return (
    <div className="telemetry-tooltip">
      {label && <div className="text-xs font-medium text-muted">{label}</div>}
      <div className="flex flex-col gap-1.5">
        {payload.map((entry, idx) => {
          const key = String(entry.dataKey ?? entry.name ?? idx);
          const numeric = typeof entry.value === "number" ? entry.value : Number(entry.value ?? 0);
          const displayValue = valueFormatter
            ? valueFormatter(numeric, key)
            : Number.isFinite(numeric)
              ? numeric.toLocaleString("zh-CN")
              : String(entry.value ?? "—");
          return (
            <div key={key} className="flex items-center justify-between gap-4 text-xs">
              <div className="flex items-center gap-2">
                <span
                  className="inline-block size-2 shrink-0 rounded-full"
                  style={{ backgroundColor: entry.color ?? "var(--accent)" }}
                />
                <span className="text-muted">{entry.name ?? key}</span>
              </div>
              <span className="font-semibold text-foreground tabular-nums">{displayValue}</span>
            </div>
          );
        })}
      </div>
    </div>
  );
}
