// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { ScoreTraceTable } from "../components/domain/ScoreTraceTable";
import { AttemptTrailTimeline } from "../components/domain/AttemptTrailTimeline";
import type { AttemptRecord, CandidateScoreTrace } from "../api/client";

afterEach(() => {
  cleanup();
});

const SAMPLE_TRACES: CandidateScoreTrace[] = [
  {
    rank: 1,
    upstreamId: "up-ant",
    upstreamName: "Anthropic Primary",
    keyId: "key-1",
    keyName: "ant-prod-01",
    upstreamProtocol: "anthropic",
    upstreamModel: "claude-sonnet-4-20250514",
    isPassthrough: true,
    excluded: false,
    spilled: false,
    stickyBoosted: true,
    healthScore: 0.96,
    tier: "healthy",
    activeInflight: 2,
    effectiveLimit: 10,
    slowdownFactor: 1.08,
    effectiveCostMultiplier: 0.85,
    estEffectivePricePerM: 2.55,
    estFailureRate: 0.012,
    estTtftMs: 420,
    estTps: 68.4,
    utilityMean: 0.912,
    utilityStd: 0.045,
    winProbability: 0.742,
    priority: 10,
    weight: 100,
    routeReason: "sticky_cache_affinity",
  },
  {
    rank: 2,
    upstreamId: "up-oai",
    upstreamName: "OpenAI Relay",
    keyId: "key-2",
    keyName: "oai-fallback-02",
    upstreamProtocol: "openai_chat",
    upstreamModel: "claude-sonnet-4",
    isPassthrough: false,
    excluded: false,
    spilled: true,
    stickyBoosted: false,
    healthScore: 0.72,
    tier: "warm",
    activeInflight: 6,
    effectiveLimit: 8,
    slowdownFactor: 1.42,
    effectiveCostMultiplier: 1.15,
    estEffectivePricePerM: 3.45,
    estFailureRate: 0.065,
    estTtftMs: 890,
    estTps: 45.2,
    utilityMean: 0.641,
    utilityStd: 0.092,
    winProbability: 0.258,
    priority: 20,
    weight: 50,
  },
  {
    rank: 0,
    upstreamId: "up-gem",
    upstreamName: "Bad Pool",
    keyId: "key-3",
    keyName: "banned-key-03",
    upstreamProtocol: "anthropic",
    upstreamModel: "claude-sonnet-4-20250514",
    isPassthrough: true,
    excluded: true,
    excludeReason: "cooldown_active",
    spilled: false,
    stickyBoosted: false,
    healthScore: 0.12,
    tier: "banned",
    activeInflight: 0,
    effectiveLimit: 1,
    slowdownFactor: 2.5,
    effectiveCostMultiplier: 1.0,
    estEffectivePricePerM: 3.0,
    estFailureRate: 0.55,
    estTtftMs: 3200,
    estTps: 10.0,
    utilityMean: 0.1,
    utilityStd: 0.25,
    winProbability: 0,
    priority: 100,
    weight: 100,
  },
];

const SAMPLE_ATTEMPTS: AttemptRecord[] = [
  {
    attempt: 1,
    upstreamId: "up-oai",
    upstreamName: "OpenAI Relay",
    keyId: "key-2",
    keyName: "oai-fallback-02",
    upstreamModel: "claude-sonnet-4",
    statusCode: 429,
    latencyMs: 650,
    ttftMs: 0,
    hedgedBranch: false,
    won: false,
    gateVerdict: "rate_limited",
    errorClass: "upstream_429",
    errorMessage: "Too many requests",
  },
  {
    attempt: 2,
    upstreamId: "up-ant",
    upstreamName: "Anthropic Primary",
    keyId: "key-1",
    keyName: "ant-prod-01",
    upstreamModel: "claude-sonnet-4-20250514",
    statusCode: 200,
    latencyMs: 1840,
    ttftMs: 410,
    hedgedBranch: true,
    won: true,
    gateVerdict: "pass",
  },
];

describe("ScoreTraceTable and AttemptTrailTimeline", () => {
  it("renders candidate decision breakdown with admission flags, health tiers, and win probabilities", () => {
    render(<ScoreTraceTable candidates={SAMPLE_TRACES} />);

    expect(screen.getByTestId("score-trace-table")).toBeTruthy();
    expect(screen.getByText("Anthropic Primary")).toBeTruthy();
    expect(screen.getByText("ant-prod-01")).toBeTruthy();
    expect(screen.getByText("#1")).toBeTruthy();
    expect(screen.getByText("直通")).toBeTruthy();
    expect(screen.getByText("粘性加权")).toBeTruthy();
    expect(screen.getByText("74.2%")).toBeTruthy();
    expect(screen.getByText("2 / 10")).toBeTruthy();
    expect(screen.getByText("减速 ×1.08")).toBeTruthy();

    // Second candidate (cross-protocol + spilled)
    expect(screen.getByText("OpenAI Relay")).toBeTruthy();
    expect(screen.getByText("跨协议")).toBeTruthy();
    expect(screen.getByText("溢出池")).toBeTruthy();
    expect(screen.getByText("25.8%")).toBeTruthy();

    // Excluded candidate
    expect(screen.getByText("banned-key-03")).toBeTruthy();
    expect(screen.getByText("cooldown_active")).toBeTruthy();
    expect(screen.getByText("冷却隔离")).toBeTruthy();
  });

  it("renders AttemptTrailTimeline with failure diagnostics and hedge winning branch", () => {
    render(<AttemptTrailTimeline attempts={SAMPLE_ATTEMPTS} />);

    expect(screen.getByTestId("attempt-trail-timeline")).toBeTruthy();
    expect(screen.getByText("第 1 次尝试")).toBeTruthy();
    expect(screen.getByText("HTTP 429")).toBeTruthy();
    expect(screen.getByText("Too many requests")).toBeTruthy();

    expect(screen.getByText("第 2 次尝试")).toBeTruthy();
    expect(screen.getByText("并发对冲分支")).toBeTruthy();
    expect(screen.getByText("最终采用")).toBeTruthy();
    expect(screen.getByText("HTTP 200")).toBeTruthy();
  });
});
