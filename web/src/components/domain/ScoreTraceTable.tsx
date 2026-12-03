import { Chip, Meter, ProgressBar, Table } from "@heroui/react";
import type { CandidateScoreTrace } from "../../api/client";
import { formatMs, formatRatioPct, formatUsd } from "../../lib/format";
import { HealthTierChip, ProtocolChip } from "./HealthTierChip";

export interface ScoreTraceTableProps {
  candidates: CandidateScoreTrace[];
  emptyMessage?: string;
}

export function ScoreTraceTable({
  candidates,
  emptyMessage = "暂无候选打分记录",
}: ScoreTraceTableProps) {
  return (
    <Table variant="secondary" data-testid="score-trace-table">
      <Table.ScrollContainer>
        <Table.Content
          aria-label="候选密钥评分明细表"
          className="w-full"
        >
          <Table.Header>
            <Table.Column isRowHeader className="w-11">
              排名
            </Table.Column>
            <Table.Column>候选密钥 / 渠道</Table.Column>
            <Table.Column>健康评分</Table.Column>
            <Table.Column>并发负载</Table.Column>
            <Table.Column>折算单价</Table.Column>
            <Table.Column>预估延迟 / 失败率</Table.Column>
            <Table.Column className="w-[124px]">选中概率</Table.Column>
          </Table.Header>
          <Table.Body
            renderEmptyState={() => (
              <div className="py-8 text-center text-sm text-muted">
                {emptyMessage}
              </div>
            )}
          >
            {candidates.map((item, idx) => {
              const winPct = Math.max(0, Math.min(100, item.winProbability * 100));
              const healthPct = Math.max(
                0,
                Math.min(100, item.healthScore <= 1 ? item.healthScore * 100 : item.healthScore),
              );
              const meterColor =
                item.tier === "healthy"
                  ? "success"
                  : item.tier === "banned"
                    ? "danger"
                    : "warning";

              return (
                <Table.Row
                  key={`${item.keyId}-${idx}`}
                  id={`${item.keyId}-${idx}`}
                  className={item.excluded ? "opacity-60" : undefined}
                >
                  <Table.Cell className="font-mono text-xs tabular-nums">
                    {item.excluded ? (
                      <Chip size="sm" variant="soft" color="danger">
                        排除
                      </Chip>
                    ) : (
                      <span className="font-semibold text-foreground">#{item.rank}</span>
                    )}
                  </Table.Cell>

                  <Table.Cell>
                    <div className="flex flex-col gap-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="whitespace-nowrap font-semibold text-foreground">
                          {item.keyName}
                        </span>
                        {item.excluded ? (
                          <Chip size="sm" variant="soft" color="danger">
                            {item.excludeReason || "已过滤"}
                          </Chip>
                        ) : (
                          <>
                            <Chip
                              size="sm"
                              variant="soft"
                              color={item.isPassthrough ? "success" : "accent"}
                            >
                              {item.isPassthrough ? "直通" : "跨协议"}
                            </Chip>
                            {item.stickyBoosted && (
                              <Chip size="sm" variant="soft" color="accent">
                                粘性加权
                              </Chip>
                            )}
                            {item.spilled && (
                              <Chip size="sm" variant="soft" color="warning">
                                溢出池
                              </Chip>
                            )}
                          </>
                        )}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-muted">
                        <span>{item.upstreamName}</span>
                        <ProtocolChip protocol={item.upstreamProtocol} />
                        <span className="font-mono">{item.upstreamModel}</span>
                      </div>
                    </div>
                  </Table.Cell>

                  <Table.Cell>
                    <div className="flex min-w-[92px] flex-col gap-1">
                      <div className="flex items-center justify-between gap-1.5">
                        <HealthTierChip tier={item.tier} />
                        <span className="font-mono text-xs tabular-nums">
                          {healthPct.toFixed(0)}
                        </span>
                      </div>
                      <Meter
                        aria-label={`${item.keyName} 健康分`}
                        value={healthPct}
                        size="sm"
                        color={meterColor}
                      >
                        <Meter.Track>
                          <Meter.Fill />
                        </Meter.Track>
                      </Meter>
                    </div>
                  </Table.Cell>

                  <Table.Cell className="whitespace-nowrap tabular-nums">
                    <div className="flex flex-col text-xs">
                      <span className="font-mono font-medium text-foreground">
                        {item.activeInflight} / {item.effectiveLimit}
                      </span>
                      <span className="text-[11px] text-muted">
                        减速 ×{item.slowdownFactor.toFixed(2)}
                      </span>
                    </div>
                  </Table.Cell>

                  <Table.Cell className="whitespace-nowrap tabular-nums">
                    <div className="flex flex-col text-xs">
                      <span className="font-mono font-medium text-foreground">
                        ×{item.effectiveCostMultiplier.toFixed(2)}
                      </span>
                      <span className="text-[11px] text-muted">
                        {formatUsd(item.estEffectivePricePerM)} / 1M
                      </span>
                    </div>
                  </Table.Cell>

                  <Table.Cell className="whitespace-nowrap tabular-nums">
                    <div className="flex flex-col text-xs">
                      <span className="font-mono text-foreground">
                        {formatMs(item.estTtftMs)} · {item.estTps.toFixed(0)} tok/s
                      </span>
                      <span className="text-[11px] text-muted">
                        失败 {formatRatioPct(item.estFailureRate, 1)}
                      </span>
                    </div>
                  </Table.Cell>

                  <Table.Cell>
                    <div className="flex min-w-[104px] flex-col gap-1 tabular-nums">
                      <div className="flex items-baseline justify-between gap-1 text-xs">
                        <span className="font-mono font-semibold text-foreground">
                          {winPct.toFixed(1)}%
                        </span>
                        <span className="font-mono text-[10px] text-muted">
                          {item.utilityMean.toFixed(2)}±{item.utilityStd.toFixed(2)}
                        </span>
                      </div>
                      <ProgressBar
                        aria-label={`${item.keyName} 胜出概率`}
                        value={winPct}
                        size="sm"
                        color={item.excluded ? "default" : winPct >= 50 ? "success" : "accent"}
                      >
                        <ProgressBar.Track>
                          <ProgressBar.Fill />
                        </ProgressBar.Track>
                      </ProgressBar>
                    </div>
                  </Table.Cell>
                </Table.Row>
              );
            })}
          </Table.Body>
        </Table.Content>
      </Table.ScrollContainer>
    </Table>
  );
}
