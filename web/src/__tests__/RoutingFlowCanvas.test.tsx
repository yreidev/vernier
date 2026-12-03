// @vitest-environment jsdom
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { RoutingFlowCanvas } from "../components/domain/RoutingFlowCanvas";
import type { TopologyGroup } from "../api/client";

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class ResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const SAMPLE_GROUPS: TopologyGroup[] = [
  {
    groupId: "grp-prod",
    groupSlug: "prod",
    groupName: "生产主力组",
    routingStrategy: "auto_cost",
    enabledKeyCount: 2,
    successCount: 18,
    inflightCount: 1,
    errorCount: 2,
    queuedCount: 0,
    fallbackGroupIds: ["grp-backup"],
    activeClients: [
      {
        requestId: "req-live-001",
        clientKeyId: "ck-1",
        clientKeyName: "alice-macbook-pro",
        clientAgent: "claude-code/1.0.2",
        inboundProtocol: "anthropic",
        operation: "messages",
        groupId: "grp-prod",
        groupName: "生产主力组",
        requestedModel: "claude-sonnet-4-20250514",
        upstreamId: "up-ant",
        upstreamName: "Anthropic Direct VIP",
        keyId: "key-vip-1",
        keyName: "corp-key-alpha",
        upstreamModel: "claude-sonnet-4-20250514",
        state: "in_flight",
        statusCode: 0,
        elapsedMs: 1200,
        ttftMs: 0,
        stickyHit: true,
        switched: false,
        statusSummary: "生成中",
        startedAt: "2026-12-02T12:00:00Z",
        updatedAt: "2026-12-02T12:00:01Z",
      },
    ],
    lanes: [
      {
        upstreamId: "up-ant",
        upstreamName: "Anthropic Direct VIP",
        protocol: "anthropic",
        keyId: "key-vip-1",
        keyName: "corp-key-alpha",
        enabled: true,
        tier: "healthy",
        healthScore: 0.96,
        activeInflight: 1,
        effectiveLimit: 10,
        costMultiplier: 0.85,
        trafficShare: 0.72,
        successCount: 14,
        inflightCount: 1,
        errorCount: 0,
        latestFlow: {
          requestId: "req-live-001",
          clientKeyId: "ck-1",
          clientKeyName: "alice-macbook-pro",
          clientAgent: "claude-code/1.0.2",
          inboundProtocol: "anthropic",
          operation: "messages",
          groupId: "grp-prod",
          groupName: "生产主力组",
          requestedModel: "claude-sonnet-4-20250514",
          upstreamId: "up-ant",
          upstreamName: "Anthropic Direct VIP",
          keyId: "key-vip-1",
          keyName: "corp-key-alpha",
          upstreamModel: "claude-sonnet-4-20250514",
          state: "in_flight",
          statusCode: 0,
          elapsedMs: 1200,
          ttftMs: 0,
          stickyHit: true,
          switched: false,
          statusSummary: "生成中",
          startedAt: "2026-12-02T12:00:00Z",
          updatedAt: "2026-12-02T12:00:01Z",
        },
      },
      {
        upstreamId: "up-relay",
        upstreamName: "Relay Secret Pool",
        protocol: "openai_chat",
        keyId: "key-relay-2",
        keyName: "relay-key-beta",
        enabled: true,
        tier: "warm",
        healthScore: 0.78,
        activeInflight: 0,
        effectiveLimit: 8,
        costMultiplier: 1.15,
        trafficShare: 0.28,
        successCount: 4,
        inflightCount: 0,
        errorCount: 2,
        latestFlow: {
          requestId: "req-cancel-002",
          clientKeyId: "ck-1",
          clientKeyName: "alice-macbook-pro",
          clientAgent: "codex-cli",
          inboundProtocol: "openai_responses",
          operation: "responses",
          groupId: "grp-prod",
          groupName: "生产主力组",
          requestedModel: "gpt-4o",
          upstreamId: "up-relay",
          upstreamName: "Relay Secret Pool",
          keyId: "key-relay-2",
          keyName: "relay-key-beta",
          upstreamModel: "gpt-4o",
          state: "canceled",
          statusCode: 499,
          elapsedMs: 920,
          ttftMs: 380,
          stickyHit: false,
          switched: false,
          statusSummary: "客户端取消",
          startedAt: "2026-12-02T11:59:00Z",
          updatedAt: "2026-12-02T11:59:01Z",
        },
      },
    ],
  },
];

const SINGLE_KEY_GROUP: TopologyGroup[] = [
  {
    groupId: "grp-single",
    groupSlug: "solo",
    groupName: "单密钥直达组",
    routingStrategy: "auto_speed",
    enabledKeyCount: 1,
    successCount: 0,
    inflightCount: 0,
    errorCount: 0,
    queuedCount: 0,
    fallbackGroupIds: [],
    activeClients: [],
    lanes: [
      {
        upstreamId: "up-solo",
        upstreamName: "Solo Channel",
        protocol: "gemini",
        keyId: "key-solo-1",
        keyName: "solo-key",
        enabled: true,
        tier: "healthy",
        healthScore: 1,
        activeInflight: 0,
        effectiveLimit: 5,
        costMultiplier: 1,
        trafficShare: 1,
        successCount: 0,
        inflightCount: 0,
        errorCount: 0,
      },
    ],
  },
];

function MaskToggleHarness({
  onSelectRequest,
}: {
  onSelectRequest?: (id: string) => void;
}) {
  const [masked, setMasked] = useState(false);
  return (
    <div>
      <button
        type="button"
        data-testid="toggle-mask"
        onClick={() => setMasked((prev) => !prev)}
      >
        账号打码
      </button>
      <RoutingFlowCanvas
        gatewayAddr="127.0.0.1:18080"
        groups={SAMPLE_GROUPS}
        masked={masked}
        onSelectRequest={onSelectRequest}
      />
    </div>
  );
}

describe("RoutingFlowCanvas", () => {
  it("renders three-column routing flow, SVG curves, decision badges, and triggers log detail click", () => {
    const onSelectRequest = vi.fn();
    render(<MaskToggleHarness onSelectRequest={onSelectRequest} />);

    expect(screen.getByTestId("routing-flow-canvas")).toBeTruthy();
    expect(screen.getByTestId("routing-flow-svg")).toBeTruthy();
    expect(screen.getByText("Claude Code")).toBeTruthy();
    expect(screen.getByText("Vernier")).toBeTruthy();
    expect(screen.getByText("127.0.0.1:18080")).toBeTruthy();
    expect(screen.getByText("Anthropic Direct VIP")).toBeTruthy();
    expect(screen.getByText("corp-key-alpha")).toBeTruthy();
    expect(screen.getByText("生成中 · 1.2s")).toBeTruthy();
    expect(screen.getByText("499 · 已取消 · 已交回客户端")).toBeTruthy();

    fireEvent.click(screen.getByTestId("topology-lane-key-vip-1"));
    expect(onSelectRequest).toHaveBeenCalledWith("req-live-001");
  });

  it("masks channel names, key names, client key names, and gateway address when 账号打码 is enabled", () => {
    render(<MaskToggleHarness />);

    // Before masking: real identifiers are visible
    expect(screen.getByText("Anthropic Direct VIP")).toBeTruthy();
    expect(screen.getByText("corp-key-alpha")).toBeTruthy();
    expect(screen.getByText("alice-macbook-pro")).toBeTruthy();
    expect(screen.getByTestId("topology-gateway-addr").textContent).toBe("127.0.0.1:18080");

    // Toggle privacy masking on
    fireEvent.click(screen.getByTestId("toggle-mask"));

    // Real identifiers must be completely scrubbed
    expect(screen.queryByText("Anthropic Direct VIP")).toBeNull();
    expect(screen.queryByText("Relay Secret Pool")).toBeNull();
    expect(screen.queryByText("corp-key-alpha")).toBeNull();
    expect(screen.queryByText("relay-key-beta")).toBeNull();
    expect(screen.queryByText("alice-macbook-pro")).toBeNull();

    // Deterministic masked labels appear
    expect(screen.getByText("渠道-**1")).toBeTruthy();
    expect(screen.getByText("渠道-**2")).toBeTruthy();
    expect(screen.getByText("密钥-**a")).toBeTruthy();
    expect(screen.getByText("密钥-**b")).toBeTruthy();
    expect(screen.getByText("访问密钥-**1")).toBeTruthy();
    expect(screen.getByTestId("topology-gateway-addr").textContent).toBe("***.***.***:****");
  });

  it("renders single-key guidance and ready state when no active clients exist", () => {
    render(
      <RoutingFlowCanvas
        gatewayAddr="127.0.0.1:18080"
        groups={SINGLE_KEY_GROUP}
        masked={false}
      />,
    );

    expect(
      screen.getByText(
        "当前分组仅启用 1 把密钥，请求固定直达；添加多把密钥后将按策略自动分流",
      ),
    ).toBeTruthy();
    expect(screen.getByText("等待请求进入 · 就绪态")).toBeTruthy();
  });
});
