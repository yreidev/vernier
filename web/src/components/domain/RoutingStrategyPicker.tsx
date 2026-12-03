import { Chip } from "@heroui/react";
import type { RoutingStrategy } from "../../api/client";
import { isAutoStrategy } from "../../lib/format";

function CostIllustration({ active }: { active: boolean }) {
  const accent = active ? "var(--accent)" : "var(--muted)";
  return (
    <svg
      viewBox="0 0 120 56"
      fill="none"
      aria-hidden="true"
      className="h-12 w-full rounded-lg bg-surface-secondary/70 p-1.5"
    >
      <rect
        x="8"
        y="34"
        width="16"
        height="14"
        rx="3"
        fill="var(--default)"
      />
      <rect
        x="29"
        y="24"
        width="16"
        height="24"
        rx="3"
        fill="var(--default)"
      />
      <rect
        x="50"
        y="16"
        width="16"
        height="32"
        rx="3"
        fill={accent}
        fillOpacity={active ? 0.28 : 0.18}
        stroke={accent}
        strokeWidth="1.25"
      />
      <path
        d="M12 22 C28 19, 40 28, 58 14 C72 8, 86 12, 108 8"
        stroke={accent}
        strokeWidth="2"
        strokeLinecap="round"
      />
      <circle cx="94" cy="34" r="11" fill={accent} fillOpacity={active ? 0.16 : 0.1} stroke={accent} strokeWidth="1.5" />
      <text
        x="94"
        y="38"
        textAnchor="middle"
        fontSize="11"
        fontWeight="700"
        fill={accent}
      >
        $
      </text>
    </svg>
  );
}

function SuccessIllustration({ active }: { active: boolean }) {
  const strokeColor = active ? "var(--success)" : "var(--muted)";
  const accent = active ? "var(--accent)" : "var(--muted)";
  return (
    <svg
      viewBox="0 0 120 56"
      fill="none"
      aria-hidden="true"
      className="h-12 w-full rounded-lg bg-surface-secondary/70 p-1.5"
    >
      <path
        d="M32 10 L48 16 V28 C48 37.5 41 44.5 32 48 C23 44.5 16 37.5 16 28 V16 L32 10 Z"
        fill={strokeColor}
        fillOpacity={active ? 0.16 : 0.1}
        stroke={strokeColor}
        strokeWidth="1.6"
        strokeLinejoin="round"
      />
      <path
        d="M25.5 28.5 L30 33 L39 23.5"
        stroke={strokeColor}
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <rect x="60" y="16" width="46" height="6" rx="3" fill="var(--default)" />
      <rect x="60" y="16" width="40" height="6" rx="3" fill={strokeColor} fillOpacity="0.8" />
      <rect x="60" y="28" width="46" height="6" rx="3" fill="var(--default)" />
      <rect x="60" y="28" width="32" height="6" rx="3" fill={accent} fillOpacity="0.7" />
      <rect x="60" y="40" width="46" height="5" rx="2.5" fill="var(--default)" />
      <rect x="60" y="40" width="18" height="5" rx="2.5" fill="var(--muted)" fillOpacity="0.45" />
    </svg>
  );
}

function SpeedIllustration({ active }: { active: boolean }) {
  const accent = active ? "var(--accent)" : "var(--muted)";
  return (
    <svg
      viewBox="0 0 120 56"
      fill="none"
      aria-hidden="true"
      className="h-12 w-full rounded-lg bg-surface-secondary/70 p-1.5"
    >
      <path
        d="M16 42 A24 24 0 0 1 64 42"
        stroke="var(--default)"
        strokeWidth="4"
        strokeLinecap="round"
      />
      <path
        d="M16 42 A24 24 0 0 1 56 24"
        stroke={accent}
        strokeWidth="4"
        strokeLinecap="round"
      />
      <line
        x1="40"
        y1="42"
        x2="54"
        y2="26"
        stroke={accent}
        strokeWidth="2.2"
        strokeLinecap="round"
      />
      <circle cx="40" cy="42" r="3" fill={accent} />
      <path
        d="M84 12 L75 28 H84 L79 44 L98 24 H88 L93 12 Z"
        fill={accent}
        fillOpacity={active ? 0.2 : 0.1}
        stroke={accent}
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function ManualPriorityIllustration({ active }: { active: boolean }) {
  const accent = active ? "var(--accent)" : "var(--muted)";
  return (
    <svg
      viewBox="0 0 180 72"
      fill="none"
      aria-hidden="true"
      className="h-16 w-full rounded-lg bg-surface-secondary/70 p-2"
    >
      {/* Row 1 - Priority 1 */}
      <rect x="8" y="10" width="164" height="14" rx="4" fill="var(--surface)" stroke={active ? accent : "var(--border)"} strokeWidth="1" />
      <circle cx="18" cy="17" r="3" fill={accent} />
      <rect x="28" y="14" width="76" height="6" rx="3" fill={accent} fillOpacity={active ? 0.85 : 0.45} />
      <rect x="114" y="14" width="48" height="6" rx="3" fill="var(--default)" />

      {/* Row 2 - Priority 2 */}
      <rect x="8" y="29" width="164" height="14" rx="4" fill="var(--surface)" stroke="var(--border)" strokeWidth="1" />
      <circle cx="18" cy="36" r="3" fill={accent} fillOpacity="0.65" />
      <rect x="28" y="33" width="54" height="6" rx="3" fill={accent} fillOpacity={active ? 0.55 : 0.3} />
      <rect x="92" y="33" width="70" height="6" rx="3" fill="var(--default)" />

      {/* Row 3 - Priority 3 */}
      <rect x="8" y="48" width="164" height="14" rx="4" fill="var(--surface)" stroke="var(--border)" strokeWidth="1" />
      <circle cx="18" cy="55" r="3" fill="var(--muted)" fillOpacity="0.5" />
      <rect x="28" y="52" width="32" height="6" rx="3" fill="var(--muted)" fillOpacity="0.45" />
      <rect x="70" y="52" width="92" height="6" rx="3" fill="var(--default)" />
    </svg>
  );
}

interface AutoOptionDef {
  id: Exclude<RoutingStrategy, "manual">;
  title: string;
  badge?: string;
  description: string;
  renderIllustration: (active: boolean) => React.ReactNode;
}

const AUTO_OPTIONS: AutoOptionDef[] = [
  {
    id: "auto_cost",
    title: "价格优先",
    badge: "推荐",
    description:
      "基于动态价格预测能力，综合缓存率、成本倍率等因素提供动态路由决策。",
    renderIllustration: (active) => <CostIllustration active={active} />,
  },
  {
    id: "auto_success",
    title: "成功率优先",
    description: "优先使用失败最少的密钥。",
    renderIllustration: (active) => <SuccessIllustration active={active} />,
  },
  {
    id: "auto_speed",
    title: "首字速度优先",
    description: "优先使用响应最快的密钥，同时兼顾可靠性。",
    renderIllustration: (active) => <SpeedIllustration active={active} />,
  },
];

export interface RoutingStrategyPickerProps {
  value: RoutingStrategy;
  onChange: (strategy: RoutingStrategy) => void;
  disabled?: boolean;
}

export function RoutingStrategyPicker({
  value,
  onChange,
  disabled = false,
}: RoutingStrategyPickerProps) {
  const isAuto = isAutoStrategy(value);
  const isManual = value === "manual";

  const handleSelect = (next: RoutingStrategy) => {
    if (disabled) return;
    onChange(next);
  };

  return (
    <div
      role="radiogroup"
      aria-label="路由策略选择器"
      className="grid grid-cols-1 gap-4 xl:grid-cols-12"
      data-testid="routing-strategy-picker"
    >
      {/* Left Large Panel: Auto (Default) */}
      <section
        className={`strategy-panel xl:col-span-8 ${isAuto ? "strategy-panel--active" : ""}`}
        data-testid="strategy-panel-auto"
        data-active={isAuto ? "true" : "false"}
      >
        <div className="mb-3.5 flex flex-wrap items-start justify-between gap-2">
          <div className="space-y-1">
            <div className="flex items-center gap-2">
              <span className="text-sm font-semibold text-foreground">自动</span>
              <Chip size="sm" variant="soft" color="accent">
                默认
              </Chip>
            </div>
            <p className="text-xs leading-relaxed text-muted">
              按选定的目标自动挑选密钥，不使用密钥的优先级和权重；请求失败后在剩下的密钥里继续挑
            </p>
          </div>
        </div>

        <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
          {AUTO_OPTIONS.map((opt) => {
            const selected = value === opt.id;
            return (
              <button
                key={opt.id}
                type="button"
                role="radio"
                aria-checked={selected}
                disabled={disabled}
                data-strategy={opt.id}
                data-selected={selected ? "true" : "false"}
                onClick={() => handleSelect(opt.id)}
                className={`strategy-subcard ${selected ? "strategy-subcard--selected" : ""} ${
                  disabled ? "cursor-not-allowed opacity-60" : ""
                }`}
              >
                {opt.renderIllustration(selected)}

                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5">
                    <span className="text-sm font-semibold text-foreground">
                      {opt.title}
                    </span>
                    {opt.badge && (
                      <Chip size="sm" variant="soft" color="success">
                        {opt.badge}
                      </Chip>
                    )}
                  </div>
                  <span
                    aria-hidden="true"
                    className={`strategy-radio-dot ${
                      selected ? "strategy-radio-dot--selected" : ""
                    }`}
                  />
                </div>

                <p className="text-xs leading-relaxed text-muted">
                  {opt.description}
                </p>
              </button>
            );
          })}
        </div>
      </section>

      {/* Right Panel: Manual */}
      <button
        type="button"
        role="radio"
        aria-checked={isManual}
        disabled={disabled}
        data-strategy="manual"
        data-selected={isManual ? "true" : "false"}
        data-testid="strategy-panel-manual"
        onClick={() => handleSelect("manual")}
        className={`strategy-panel flex flex-col justify-between gap-4 text-left outline-none focus-visible:ring-2 focus-visible:ring-focus xl:col-span-4 ${
          isManual ? "strategy-panel--active" : ""
        } ${disabled ? "cursor-not-allowed opacity-60" : "cursor-pointer"}`}
      >
        <div className="space-y-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-sm font-semibold text-foreground">手动</span>
            <span
              aria-hidden="true"
              className={`strategy-radio-dot ${
                isManual ? "strategy-radio-dot--selected" : ""
              }`}
            />
          </div>

          <p className="text-xs leading-relaxed text-muted">
            按密钥自己的优先级依次尝试；同一优先级内按权重比例随机挑选。
          </p>
        </div>

        <ManualPriorityIllustration active={isManual} />

        <div className="flex items-center justify-between border-t border-border/60 pt-2.5 text-[11px] text-muted">
          <span>优先级数值越大越先调度</span>
          <span className="font-medium text-foreground">
            {isManual ? "已启用优先级/权重" : "切换以启用静态权重"}
          </span>
        </div>
      </button>
    </div>
  );
}
