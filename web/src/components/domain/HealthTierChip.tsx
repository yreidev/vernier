import { Chip } from "@heroui/react";
import type { HealthTier, Protocol, RoutingStrategy } from "../../api/client";
import { HEALTH_TIER_META, PROTOCOL_META, STRATEGY_META } from "../../lib/format";

export function HealthTierChip({ tier }: { tier: HealthTier }) {
  const meta = HEALTH_TIER_META[tier] ?? HEALTH_TIER_META.healthy;
  if (meta.isRisky) {
    return (
      <Chip size="sm" variant="soft" className="chip-risky font-medium">
        {meta.label}
      </Chip>
    );
  }
  return (
    <Chip size="sm" variant="soft" color={meta.color} className="font-medium">
      {meta.label}
    </Chip>
  );
}

export function ProtocolChip({ protocol }: { protocol: string }) {
  const meta = PROTOCOL_META[protocol as Protocol];
  if (!meta) {
    return (
      <Chip size="sm" variant="soft" color="default">
        {protocol}
      </Chip>
    );
  }
  return (
    <Chip size="sm" variant="soft" color={meta.color}>
      {meta.short}
    </Chip>
  );
}

export function StrategyChip({ strategy }: { strategy: RoutingStrategy }) {
  const meta = STRATEGY_META[strategy];
  return (
    <Chip
      size="sm"
      variant="soft"
      color={strategy === "manual" ? "default" : "accent"}
    >
      {meta?.label ?? strategy}
    </Chip>
  );
}
