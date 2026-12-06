import { afterEach, describe, expect, it, vi, beforeEach } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { LogsPage } from "../pages/LogsPage";
import { apiClient } from "../api/client";
import { formatRejectStageLabel, REJECT_STAGE_META } from "../lib/format";

describe("LogsPage status filter tabs and drawer stability", () => {
  const getSpy = vi.spyOn(apiClient, "GET");

  afterEach(() => {
    cleanup();
  });

  beforeEach(() => {
    const okResp = new Response(null, { status: 200 });
    getSpy.mockReset();
    getSpy.mockImplementation((async (path: string, opts?: { params?: { query?: { status?: string } } }) => {
      if (path === "/groups") {
        return { data: { items: [{ id: "grp_default", name: "Default", slug: "default" }] }, error: undefined, response: okResp };
      }
      if (path === "/upstreams") {
        return {
          data: {
            items: [
              {
                id: "up_mock",
                name: "Mock OpenAI",
                keys: [{ id: "uk_1", name: "Primary Key" }],
              },
            ],
          },
          error: undefined,
          response: okResp,
        };
      }
      if (path === "/logs") {
        const status = opts?.params?.query?.status ?? "all";
        if (status === "canceled") {
          return {
            data: {
              items: [
                {
                  id: "req_499_cancel",
                  createdAt: "2026-12-03T01:15:00Z",
                  clientKeyId: "ck_1",
                  groupId: "grp_default",
                  routingStrategy: "auto_cost",
                  inboundProtocol: "openai_chat",
                  upstreamProtocol: "openai_chat",
                  isPassthrough: true,
                  requestedModel: "gpt-cancel-me",
                  upstreamModel: "gpt-cancel-me",
                  upstreamId: "up_mock",
                  upstreamKeyId: "uk_1",
                  statusCode: 499,
                  errorClass: "client_canceled",
                  errorMessage: "client canceled request",
                  attempts: 1,
                  hedged: false,
                  hedgeWon: false,
                  cacheAffinityHit: false,
                  ttftMs: 0,
                  totalMs: 350,
                  inputTokens: 0,
                  outputTokens: 0,
                  cacheReadTokens: 0,
                  cacheWriteTokens: 0,
                  estimatedCostUsd: 0,
                },
              ],
              total: 1,
              page: 1,
              pageSize: 20,
            },
            error: undefined,
            response: okResp,
          };
        }
        if (status === "stream_aborted") {
          return {
            data: { items: [], total: 0, page: 1, pageSize: 20 },
            error: undefined,
            response: okResp,
          };
        }
        return {
          data: {
            items: [
              {
                id: "req_502_fail",
                createdAt: "2026-12-03T01:14:00Z",
                clientKeyId: "ck_1",
                groupId: "grp_default",
                routingStrategy: "auto_cost",
                inboundProtocol: "openai_chat",
                upstreamProtocol: "openai_chat",
                isPassthrough: true,
                requestedModel: "gpt-forensics-fail",
                upstreamModel: "gpt-forensics-fail",
                upstreamId: "up_mock",
                upstreamKeyId: "uk_1",
                statusCode: 502,
                errorClass: "server_or_transport",
                errorMessage: "Simulated upstream 502 error",
                attempts: 2,
                hedged: false,
                hedgeWon: false,
                cacheAffinityHit: false,
                ttftMs: 0,
                totalMs: 120,
                inputTokens: 0,
                outputTokens: 0,
                cacheReadTokens: 0,
                cacheWriteTokens: 0,
                estimatedCostUsd: 0,
              },
              {
                id: "req_401_reject",
                createdAt: "2026-12-03T01:13:00Z",
                clientKeyId: "ck_1",
                groupId: "",
                routingStrategy: "auto_cost",
                inboundProtocol: "openai_chat",
                upstreamProtocol: "",
                isPassthrough: false,
                requestedModel: "gpt-ingress-reject",
                upstreamModel: "",
                upstreamId: "",
                upstreamKeyId: "",
                statusCode: 401,
                errorClass: "auth_error",
                errorMessage: "unauthorized key",
                attempts: 0,
                hedged: false,
                hedgeWon: false,
                cacheAffinityHit: false,
                ttftMs: 0,
                totalMs: 3,
                inputTokens: 0,
                outputTokens: 0,
                cacheReadTokens: 0,
                cacheWriteTokens: 0,
                estimatedCostUsd: 0,
              },
            ],
            total: 2,
            page: 1,
            pageSize: 20,
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: {}, error: undefined, response: okResp };
    }) as never);
  });

  it("switches status filter tabs cleanly without hanging even across empty states", async () => {
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <LogsPage />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("gpt-forensics-fail")).toBeTruthy();
      expect(screen.getByText("上游渠道")).toBeTruthy();
      const table = within(screen.getByLabelText("请求日志列表"));
      expect(table.getByText("Mock OpenAI")).toBeTruthy();
      expect(table.getByText("Primary Key")).toBeTruthy();
      expect(table.getByText("Default")).toBeTruthy();
      expect(table.getByText("—")).toBeTruthy();
    });

    fireEvent.click(screen.getByRole("tab", { name: "客户端取消 (499)" }));
    await waitFor(() => {
      expect(screen.getByText("gpt-cancel-me")).toBeTruthy();
    });

    fireEvent.click(screen.getByRole("tab", { name: "流式中断" }));
    await waitFor(() => {
      expect(screen.getByText("当前筛选条件下暂无请求日志")).toBeTruthy();
    });

    fireEvent.click(screen.getByRole("tab", { name: "失败" }));
    await waitFor(() => {
      expect(screen.getByText("gpt-forensics-fail")).toBeTruthy();
    });
  });

  it("renders protocol-aware per-request cache hit rate in table and detail drawer", async () => {
    const okResp = new Response(null, { status: 200 });
    getSpy.mockImplementation((async (path: string) => {
      if (path === "/groups") {
        return { data: { items: [{ id: "grp_default", name: "Default", slug: "default" }] }, error: undefined, response: okResp };
      }
      if (path === "/upstreams") {
        return {
          data: {
            items: [{ id: "up_mock", name: "Mock OpenAI", keys: [{ id: "uk_1", name: "Primary Key" }] }],
          },
          error: undefined,
          response: okResp,
        };
      }
      if (path === "/logs") {
        return {
          data: {
            items: [
              {
                id: "req_oai_warm",
                createdAt: "2026-12-05T06:55:17Z",
                clientKeyId: "ck_1",
                groupId: "grp_default",
                routingStrategy: "auto_cost",
                inboundProtocol: "openai_responses",
                upstreamProtocol: "openai_responses",
                isPassthrough: true,
                requestedModel: "gpt-6.1-sol",
                upstreamModel: "gpt-6.1-sol",
                upstreamId: "up_mock",
                upstreamKeyId: "uk_1",
                statusCode: 200,
                errorClass: "",
                errorMessage: "",
                attempts: 1,
                hedged: false,
                hedgeWon: false,
                cacheAffinityHit: true,
                ttftMs: 1827,
                totalMs: 8896,
                inputTokens: 75622,
                outputTokens: 189,
                cacheReadTokens: 66944,
                cacheWriteTokens: 0,
                estimatedCostUsd: 0.01888,
              },
              {
                id: "req_anth_warm",
                createdAt: "2026-12-05T06:50:00Z",
                clientKeyId: "ck_1",
                groupId: "grp_default",
                routingStrategy: "auto_cost",
                inboundProtocol: "anthropic",
                upstreamProtocol: "anthropic",
                isPassthrough: true,
                requestedModel: "claude-sonnet-4-5",
                upstreamModel: "claude-sonnet-4-5",
                upstreamId: "up_mock",
                upstreamKeyId: "uk_1",
                statusCode: 200,
                errorClass: "",
                errorMessage: "",
                attempts: 1,
                hedged: false,
                hedgeWon: false,
                cacheAffinityHit: true,
                ttftMs: 900,
                totalMs: 3200,
                inputTokens: 100,
                outputTokens: 50,
                cacheReadTokens: 800,
                cacheWriteTokens: 100,
                estimatedCostUsd: 0.005,
              },
              {
                id: "req_cold",
                createdAt: "2026-12-05T09:16:43Z",
                clientKeyId: "ck_1",
                groupId: "grp_default",
                routingStrategy: "auto_cost",
                inboundProtocol: "openai_responses",
                upstreamProtocol: "openai_responses",
                isPassthrough: true,
                requestedModel: "gpt-cold-model",
                upstreamModel: "gpt-cold-model",
                upstreamId: "up_mock",
                upstreamKeyId: "uk_1",
                statusCode: 200,
                errorClass: "",
                errorMessage: "",
                attempts: 1,
                hedged: false,
                hedgeWon: false,
                cacheAffinityHit: false,
                ttftMs: 2034,
                totalMs: 5100,
                inputTokens: 16094,
                outputTokens: 184,
                cacheReadTokens: 0,
                cacheWriteTokens: 0,
                estimatedCostUsd: 0.004,
              },
              {
                id: "req_zero_err",
                createdAt: "2026-12-05T09:10:00Z",
                clientKeyId: "ck_1",
                groupId: "grp_default",
                routingStrategy: "auto_cost",
                inboundProtocol: "openai_responses",
                upstreamProtocol: "openai_responses",
                isPassthrough: true,
                requestedModel: "gpt-err-zero",
                upstreamModel: "gpt-err-zero",
                upstreamId: "up_mock",
                upstreamKeyId: "uk_1",
                statusCode: 502,
                errorClass: "server_or_transport",
                errorMessage: "upstream failed",
                attempts: 1,
                hedged: false,
                hedgeWon: false,
                cacheAffinityHit: false,
                ttftMs: 0,
                totalMs: 300,
                inputTokens: 0,
                outputTokens: 0,
                cacheReadTokens: 0,
                cacheWriteTokens: 0,
                estimatedCostUsd: 0,
              },
            ],
            total: 4,
            page: 1,
            pageSize: 20,
          },
          error: undefined,
          response: okResp,
        };
      }
      if (path === "/logs/{logId}") {
        return {
          data: {
            summary: {
              id: "req_oai_warm",
              createdAt: "2026-12-05T06:55:17Z",
              clientKeyId: "ck_1",
              groupId: "grp_default",
              routingStrategy: "auto_cost",
              inboundProtocol: "openai_responses",
              upstreamProtocol: "openai_responses",
              isPassthrough: true,
              requestedModel: "gpt-6.1-sol",
              upstreamModel: "gpt-6.1-sol",
              upstreamId: "up_mock",
              upstreamKeyId: "uk_1",
              statusCode: 200,
              errorClass: "",
              errorMessage: "",
              attempts: 1,
              hedged: false,
              hedgeWon: false,
              cacheAffinityHit: true,
              ttftMs: 1827,
              totalMs: 8896,
              inputTokens: 75622,
              outputTokens: 189,
              cacheReadTokens: 66944,
              cacheWriteTokens: 0,
              estimatedCostUsd: 0.01888,
            },
            attemptTrail: [],
            scoreTrace: [],
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: {}, error: undefined, response: okResp };
    }) as never);

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <LogsPage />
      </QueryClientProvider>,
    );

    const table = await waitFor(() => within(screen.getByLabelText("请求日志列表")));
    await waitFor(() => {
      expect(table.getByText(/缓存 88\.5%/)).toBeTruthy();
      expect(table.getByText(/缓存 80\.0%/)).toBeTruthy();
      expect(table.getAllByText(/缓存 0%/)).toHaveLength(1);
    });

    fireEvent.click(table.getByText("gpt-6.1-sol"));
    await waitFor(() => {
      expect(screen.getByText(/缓存读 66\.9K \(88\.5%\)/)).toBeTruthy();
    });
  });

  it("maps every backend RejectStage enum to Chinese labels and renders them in table and drawer", async () => {
    const expectedStages: Record<string, string> = {
      auth: "访问鉴权拦截",
      group_acl: "分组访问权限拦截",
      payload_parse: "请求载荷解析拦截",
      model_acl: "模型白名单拦截",
      client_concurrency: "下游并发上限拦截",
      client_ratelimit: "下游 RPM/TPM 限速拦截",
      no_candidates: "无可用上游候选拦截",
      executor_unavailable: "执行引擎不可用拦截",
      client_disconnect: "客户端主动断开",
    };

    expect(Object.keys(REJECT_STAGE_META).sort()).toEqual(
      Object.keys(expectedStages).sort(),
    );
    for (const [stage, label] of Object.entries(expectedStages)) {
      expect(formatRejectStageLabel(stage)).toBe(label);
    }
    expect(formatRejectStageLabel("")).toBe("");
    expect(formatRejectStageLabel(undefined)).toBe("");
    expect(formatRejectStageLabel("unknown_stage")).toBe("unknown_stage");

    const okResp = new Response(null, { status: 200 });
    const rejectedSummary = {
      id: "req_model_acl",
      createdAt: "2026-12-06T03:10:00Z",
      clientKeyId: "ck_1",
      groupId: "grp_default",
      routingStrategy: "auto_cost" as const,
      inboundProtocol: "anthropic" as const,
      upstreamProtocol: "",
      isPassthrough: false,
      requestedModel: "claude-blocked-model",
      upstreamModel: "",
      upstreamId: "",
      upstreamKeyId: "",
      statusCode: 403,
      rejectStage: "model_acl",
      errorClass: "auth_error",
      errorMessage: 'model "claude-blocked-model" is not allowed for this API key',
      attempts: 0,
      hedged: false,
      hedgeWon: false,
      cacheAffinityHit: false,
      ttftMs: 0,
      totalMs: 2,
      inputTokens: 0,
      outputTokens: 0,
      cacheReadTokens: 0,
      cacheWriteTokens: 0,
      estimatedCostUsd: 0,
    };

    getSpy.mockImplementation((async (path: string) => {
      if (path === "/groups") {
        return {
          data: { items: [{ id: "grp_default", name: "Default", slug: "default" }] },
          error: undefined,
          response: okResp,
        };
      }
      if (path === "/upstreams") {
        return { data: { items: [] }, error: undefined, response: okResp };
      }
      if (path === "/logs") {
        return {
          data: {
            items: [
              rejectedSummary,
              {
                ...rejectedSummary,
                id: "req_rate_limit",
                requestedModel: "gpt-rate-limited",
                statusCode: 429,
                rejectStage: "client_ratelimit",
                errorClass: "rate_limit",
                errorMessage: "client key rate limit exceeded",
              },
              {
                ...rejectedSummary,
                id: "req_no_cands",
                requestedModel: "gpt-no-candidates",
                statusCode: 503,
                rejectStage: "no_candidates",
                errorClass: "model_unavailable",
                errorMessage: "no available upstream candidates",
              },
              {
                ...rejectedSummary,
                id: "req_payload_err",
                requestedModel: "",
                statusCode: 400,
                rejectStage: "payload_parse",
                errorClass: "client_invalid",
                errorMessage: "request body is not valid JSON",
              },
            ],
            total: 4,
            page: 1,
            pageSize: 20,
          },
          error: undefined,
          response: okResp,
        };
      }
      if (path === "/logs/{logId}") {
        return {
          data: {
            summary: rejectedSummary,
            attemptTrail: [],
            scoreTrace: [],
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: {}, error: undefined, response: okResp };
    }) as never);

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <LogsPage />
      </QueryClientProvider>,
    );

    const table = await waitFor(() => within(screen.getByLabelText("请求日志列表")));
    await waitFor(() => {
      expect(table.getByText("模型白名单拦截")).toBeTruthy();
      expect(table.getByText("下游 RPM/TPM 限速拦截")).toBeTruthy();
      expect(table.getByText("无可用上游候选拦截")).toBeTruthy();
      expect(table.getByText("请求载荷解析拦截")).toBeTruthy();
    });
    expect(table.queryByText("model_acl")).toBeNull();
    expect(table.queryByText("client_ratelimit")).toBeNull();
    expect(table.queryByText("no_candidates")).toBeNull();
    expect(table.queryByText("payload_parse")).toBeNull();

    fireEvent.click(table.getByText("claude-blocked-model"));
    await waitFor(() => {
      expect(screen.getByTestId("reject-stage-badge").textContent).toContain(
        "拦截阶段：模型白名单拦截",
      );
    });
  });
});
