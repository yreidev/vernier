import { Check } from "@gravity-ui/icons";
import { Description, Label } from "@heroui/react";
import type { Capability } from "../../api/client";
import { CAPABILITY_LIST, CAPABILITY_META } from "../../lib/format";

export interface CapabilityToggleGroupProps {
  label: string;
  description?: string;
  value: Capability[];
  onChange: (next: Capability[]) => void;
  tone?: "accent" | "danger";
}

export function CapabilityToggleGroup({
  label,
  description,
  value,
  onChange,
  tone = "accent",
}: CapabilityToggleGroupProps) {
  const toggle = (cap: Capability) => {
    if (value.includes(cap)) {
      onChange(value.filter((item) => item !== cap));
    } else {
      onChange([...value, cap]);
    }
  };

  return (
    <div className="flex flex-col gap-2">
      <div>
        <Label className="text-sm font-medium text-foreground">{label}</Label>
        {description && (
          <Description className="text-xs">{description}</Description>
        )}
      </div>

      <div className="flex flex-wrap gap-2">
        {CAPABILITY_LIST.map((cap) => {
          const active = value.includes(cap);
          const meta = CAPABILITY_META[cap];
          const activeClasses =
            tone === "danger"
              ? "border-danger bg-danger/12 text-danger shadow-2xs"
              : "border-accent bg-accent text-accent-foreground shadow-2xs";

          return (
            <button
              key={cap}
              type="button"
              aria-pressed={active}
              onClick={() => toggle(cap)}
              className={`inline-flex cursor-pointer items-center gap-1.5 rounded-xl border px-3 py-1.5 text-xs font-medium transition-colors whitespace-nowrap ${
                active
                  ? activeClasses
                  : "border-border/80 bg-surface text-foreground hover:border-accent/50"
              }`}
            >
              {active && <Check className="size-3.5" />}
              <span>{meta.label}</span>
            </button>
          );
        })}
      </div>
    </div>
  );
}
