import createClient, { type Middleware } from "openapi-fetch";
import type { components, paths } from "./schema";

export type Protocol = components["schemas"]["Protocol"];
export type RoutingStrategy = components["schemas"]["RoutingStrategy"];
export type HealthTier = components["schemas"]["HealthTier"];
export type Capability = components["schemas"]["Capability"];
export type QueuePolicy = components["schemas"]["QueuePolicy"];
export type ErrorRuleAction = components["schemas"]["ErrorRuleAction"];
export type ErrorRuleUpsertRequest = components["schemas"]["ErrorRuleUpsertRequest"];
export type ErrorRuleView = components["schemas"]["ErrorRuleView"];
export type ErrorRuleListResponse = components["schemas"]["ErrorRuleListResponse"];
export type LiveRouteFlow = components["schemas"]["LiveRouteFlow"];
export type TopologyLane = components["schemas"]["TopologyLane"];
export type TopologyGroup = components["schemas"]["TopologyGroup"];
export type RoutingTopologyResponse = components["schemas"]["RoutingTopologyResponse"];
export type SystemEventView = components["schemas"]["SystemEventView"];
export type SystemEventsResponse = components["schemas"]["SystemEventsResponse"];
export type AttemptForensics = components["schemas"]["AttemptForensics"];
export type RequestShapeSummary = components["schemas"]["RequestShapeSummary"];
export type UpstreamType = components["schemas"]["UpstreamType"];
export type UpstreamSyncConfigInput = components["schemas"]["UpstreamSyncConfigInput"];
export type UpstreamSyncConfigView = components["schemas"]["UpstreamSyncConfigView"];
export type BalanceStatus = components["schemas"]["BalanceStatus"];
export type BalanceWindow = components["schemas"]["BalanceWindow"];
export type BalanceSnapshot = components["schemas"]["BalanceSnapshot"];
export type CustomBalanceConfig = components["schemas"]["CustomBalanceConfig"];
export type UpstreamBalanceConfigInput = components["schemas"]["UpstreamBalanceConfigInput"];
export type UpstreamBalanceConfigView = components["schemas"]["UpstreamBalanceConfigView"];
export type KeyBalanceCheckResponse = components["schemas"]["KeyBalanceCheckResponse"];
export type UpstreamBalanceCheckResponse = components["schemas"]["UpstreamBalanceCheckResponse"];
export type AllBalancesCheckResponse = components["schemas"]["AllBalancesCheckResponse"];
export type ServerChanMaxSendKeySource = components["schemas"]["ServerChanMaxSendKeySource"];
export type ServerChanMaxSettingsView = components["schemas"]["ServerChanMaxSettingsView"];
export type ServerChanMaxSettingsUpdateRequest =
  components["schemas"]["ServerChanMaxSettingsUpdateRequest"];
export type ServerChanMaxTestResponse = components["schemas"]["ServerChanMaxTestResponse"];
export type ApiError = components["schemas"]["ApiError"];
export type AuthStatusResponse = components["schemas"]["AuthStatusResponse"];
export type OverviewResponse = components["schemas"]["OverviewResponse"];
export type TelemetryBucket = components["schemas"]["TelemetryBucket"];
export type KeyHealthMatrixItem = components["schemas"]["KeyHealthMatrixItem"];
export type UpstreamView = components["schemas"]["UpstreamView"];
export type UpstreamUpsertRequest = components["schemas"]["UpstreamUpsertRequest"];
export type UpstreamKeyView = components["schemas"]["UpstreamKeyView"];
export type UpstreamKeyCreateRequest = components["schemas"]["UpstreamKeyCreateRequest"];
export type UpstreamKeyUpdateRequest = components["schemas"]["UpstreamKeyUpdateRequest"];
export type FetchModelsPreviewRequest = components["schemas"]["FetchModelsPreviewRequest"];
export type FetchModelsPreviewResponse = components["schemas"]["FetchModelsPreviewResponse"];
export type UpstreamCandidateGroup = components["schemas"]["UpstreamCandidateGroup"];
export type SyncKeyRatioRequest = components["schemas"]["SyncKeyRatioRequest"];
export type SyncKeyRatioResponse = components["schemas"]["SyncKeyRatioResponse"];
export type SyncUpstreamRatiosResponse = components["schemas"]["SyncUpstreamRatiosResponse"];
export type NewApiPreviewRequest = components["schemas"]["NewApiPreviewRequest"];
export type NewApiGroupPreviewItem = components["schemas"]["NewApiGroupPreviewItem"];
export type NewApiPreviewResponse = components["schemas"]["NewApiPreviewResponse"];
export type NewApiSyncGroupSelection = components["schemas"]["NewApiSyncGroupSelection"];
export type NewApiSyncRequest = components["schemas"]["NewApiSyncRequest"];
export type NewApiSyncItemResult = components["schemas"]["NewApiSyncItemResult"];
export type NewApiSyncResponse = components["schemas"]["NewApiSyncResponse"];
export type UpstreamKeysBatchRequest = components["schemas"]["UpstreamKeysBatchRequest"];
export type UpstreamKeysBatchResponse = components["schemas"]["UpstreamKeysBatchResponse"];
export type SyncModelsResponse = components["schemas"]["SyncModelsResponse"];
export type ProbeKeyResponse = components["schemas"]["ProbeKeyResponse"];
export type RouteGroupView = components["schemas"]["RouteGroupView"];
export type RouteGroupUpsertRequest = components["schemas"]["RouteGroupUpsertRequest"];
export type GroupUpstreamBindingInput = components["schemas"]["GroupUpstreamBindingInput"];
export type GroupKeyBindingInput = components["schemas"]["GroupKeyBindingInput"];
export type SimulateRouteRequest = components["schemas"]["SimulateRouteRequest"];
export type SimulateRouteResponse = components["schemas"]["SimulateRouteResponse"];
export type CandidateScoreTrace = components["schemas"]["CandidateScoreTrace"];
export type ModelPriceView = components["schemas"]["ModelPriceView"];
export type ModelPriceUpsertRequest = components["schemas"]["ModelPriceUpsertRequest"];
export type ModelPriceSyncSettingsView = components["schemas"]["ModelPriceSyncSettingsView"];
export type ModelPriceSyncSettingsUpdateRequest =
  components["schemas"]["ModelPriceSyncSettingsUpdateRequest"];
export type ModelPriceSyncResultResponse = components["schemas"]["ModelPriceSyncResultResponse"];
export type ClientKeyView = components["schemas"]["ClientKeyView"];
export type ClientKeyUpsertRequest = components["schemas"]["ClientKeyUpsertRequest"];
export type ClientKeyCreateResponse = components["schemas"]["ClientKeyCreateResponse"];
export type ActiveSessionView = components["schemas"]["ActiveSessionView"];
export type RequestLogSummary = components["schemas"]["RequestLogSummary"];
export type RequestLogListResponse = components["schemas"]["RequestLogListResponse"];
export type AttemptRecord = components["schemas"]["AttemptRecord"];
export type RequestLogDetailResponse = components["schemas"]["RequestLogDetailResponse"];

export class ApiRequestError extends Error {
  readonly status: number;
  readonly code: string;
  readonly detail?: string;

  constructor(status: number, code: string, message: string, detail?: string) {
    super(message);
    this.name = "ApiRequestError";
    this.status = status;
    this.code = code;
    this.detail = detail;
  }
}

type UnauthorizedHandler = () => void;
let unauthorizedHandler: UnauthorizedHandler | null = null;

export function registerUnauthorizedHandler(handler: UnauthorizedHandler | null): void {
  unauthorizedHandler = handler;
}

const authRedirectMiddleware: Middleware = {
  async onResponse({ request, response }) {
    if (response.status === 401) {
      const url = request.url;
      if (!url.includes("/auth/login") && !url.includes("/auth/status")) {
        unauthorizedHandler?.();
      }
    }
    return response;
  },
};

function resolveApiBaseUrl(): string {
  if (
    typeof window !== "undefined" &&
    window.location?.origin &&
    window.location.origin !== "null"
  ) {
    return `${window.location.origin}/api/admin`;
  }
  return "http://localhost/api/admin";
}

export const apiClient = createClient<paths>({
  baseUrl: resolveApiBaseUrl(),
  credentials: "include",
  fetch: (request: Request) => globalThis.fetch(request),
});

apiClient.use(authRedirectMiddleware);

export function unwrapData<T>(result: {
  data?: T;
  error?: unknown;
  response: Response;
}): T {
  if (result.error !== undefined || !result.response.ok) {
    const err = result.error as Partial<ApiError> | undefined;
    throw new ApiRequestError(
      result.response.status,
      err?.code ?? `HTTP_${result.response.status}`,
      err?.message ?? result.response.statusText ?? "请求失败",
      err?.detail,
    );
  }
  return result.data as T;
}

export function unwrapVoid(result: {
  error?: unknown;
  response: Response;
}): void {
  if (result.error !== undefined || !result.response.ok) {
    const err = result.error as Partial<ApiError> | undefined;
    throw new ApiRequestError(
      result.response.status,
      err?.code ?? `HTTP_${result.response.status}`,
      err?.message ?? result.response.statusText ?? "请求失败",
      err?.detail,
    );
  }
}
