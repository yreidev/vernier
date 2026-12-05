import type { ReactNode } from "react";
import NumberFlow, { type Format } from "@number-flow/react";
import { Card, Chip, ProgressBar } from "@heroui/react";

export interface KpiCardProps {
  title: string;
  value: number;
  emptyText?: string;
  format?: Format;
  prefix?: string;
  suffix?: string;
  icon: ReactNode;
  tone?: "accent" | "success" | "warning" | "danger";
  badgeText?: string;
  badgeColor?: "default" | "accent" | "success" | "warning" | "danger";
  subtitle?: ReactNode;
  progressValue?: number;
  progressColor?: "default" | "accent" | "success" | "warning" | "danger";
}

export function KpiCard({
  title,
  value,
  emptyText,
  format,
  prefix,
  suffix,
  icon,
  tone = "accent",
  badgeText,
  badgeColor = "default",
  subtitle,
  progressValue,
  progressColor = "accent",
}: KpiCardProps) {
  const safeValue = Number.isFinite(value) ? value : 0;

  return (
    <Card className="metric-card border border-border/70 bg-surface p-4 shadow-xs">
      <div className="mb-2 flex items-center justify-between gap-1.5">
        <div className="flex min-w-0 items-center gap-2">
          <div className={`metric-card__icon metric-card__icon--${tone}`}>{icon}</div>
          <span className="truncate text-[13px] font-medium text-muted" title={title}>
            {title}
          </span>
        </div>
        {badgeText && (
          <Chip
            size="sm"
            variant="soft"
            color={badgeColor}
            className="shrink-0 whitespace-nowrap tabular-nums"
          >
            {badgeText}
          </Chip>
        )}
      </div>

      <div className="flex items-baseline gap-2">
        <div className="text-2xl font-semibold tracking-tight text-foreground tabular-nums">
          {emptyText ? (
            <span className="text-muted">{emptyText}</span>
          ) : (
            <NumberFlow
              value={safeValue}
              format={format}
              prefix={prefix}
              suffix={suffix}
            />
          )}
        </div>
      </div>

      {subtitle && (
        <div className="mt-1.5 text-xs text-muted tabular-nums">{subtitle}</div>
      )}

      {typeof progressValue === "number" && (
        <div className="mt-3">
          <ProgressBar
            aria-label={title}
            value={Math.max(0, Math.min(100, progressValue))}
            size="sm"
            color={progressColor}
          >
            <ProgressBar.Track>
              <ProgressBar.Fill />
            </ProgressBar.Track>
          </ProgressBar>
        </div>
      )}
    </Card>
  );
}
