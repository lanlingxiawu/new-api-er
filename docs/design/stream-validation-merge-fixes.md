# 严格流式校验合并逻辑修复方案

状态：已实施并完成回归验证。

## 1. 目标与范围

修复代码合并及三级配置联动中存在的 3 处严格流式校验缺口：

1. **渠道设置合并缺陷**：`UpdateChannel` 在渠道已配置 `account_balance_token` 且未修改该字段时，保留脱敏凭据会重写整个 `setting` JSON，抹除 `"stream_protocol_validation": null`（以及 `"claude_stream_validation": null`），导致无法将渠道严格流式校验重置为“继承全局”。
2. **上游 `requestplugin` 合并与严格流式冲突 / 断层**：
   - `OpenaiRealtimeHandler` 已分流到 `managedRealtimeHandler` 与 `mainRealtimeHandler`，`19d8de1c3` 合入旧死分支的 `requestplugin.NewRealtime` 从未执行；需在两条现行路径接入，并明确写失败优先退出及严格多轮次预留/报告顺序。
   - HTTP 链路中 `requestplugin.Reply` 的 `finishReply()` 晚于处理器内的 `FinalizeStreamUsage` 与 `strictClaudeStream` 结算，且 `BeginStreamAttempt` 未清理跨重试残留的 `FinishReply`；同时 `strictClaudeStream` 禁用 `StreamSession` 后会忽略 `reply_stopped` 并按未脱敏/未拦截的原文计数。
3. **上游 `providerplugin` WebSocket 转换未接入流式门控**：`providerplugin.openWebSocket` 返回合成 HTTP 200 响应前未调用 `ObserveTransport` / `ObserveHTTP`，导致 `StreamResponseGate` 未开启、严格流式与严格结算被跳过。

不新增数据库表、列、索引、迁移、HTTP 接口或权限项；不改变既有三级优先级（用户 > 渠道 > 全局）、不改变 `main` 兼容态与严格态既定计费口径。

---

## 2. Existing Logic and Related-Path Findings

### 2.1 渠道设置更新链（已核实）
- **入口**：`controller/channel.go:1442` `UpdateChannel` 依次调用 `validateChannel`（第 1485 行，内部 `ValidateSettings` 校验 JSON 结构与传输参数）、`preserveSensitiveChannelSettingsForUpdate`（第 1516 行）和 `channel.Channel.PreserveStreamValidationSetting(originChannel)`（第 1517 行）。
- **缺陷**：`controller/channel.go:97-110` 的 `preserveSensitiveChannelSettingsForUpdate` 在 `incomingToken == "***"` 且 `originSetting.AccountBalanceToken != ""` 时，构造 `dto.ChannelSettings` 并调用 `model/channel.go:1747` 的 `channel.SetSetting(incomingSetting)` 覆盖 `*channel.Setting`。由于 `relaykit/dto/channel_settings.go:16-17` 中 `ClaudeStreamValidation *bool` 与 `StreamProtocolValidation *bool` 带有 `omitempty`，为 `nil` 的显式 `null` 键（以及结构体未覆盖的扩展键）会被序列化丢弃。随后 `model/claude_stream_policy.go:96-139` 的 `PreserveStreamValidationSetting` 检查 `settings["stream_protocol_validation"]` 缺失，误走 `else` 分支把旧值重新回填。
- **补充细节**：`PreserveStreamValidationSetting` 的 `else` 分支对显式提交 `"claude_stream_validation": null` 未删除该键也未校类型；`AddChannel`（`controller/channel.go:933`）不调用 `preserveSensitiveChannelSettingsForUpdate`，不受此缺陷影响。

### 2.2 Realtime 与 `requestplugin.NewRealtime`（已核实）
- **入口**：`controller/relay.go:156-157` 对 `RelayFormatOpenAIRealtime` 调用 `requestplugin.StartRealtime(c)`；`relay/websocket.go:53-59` 调用 `adaptor.DoResponse` 后调用 `service.PostWssConsumeQuota`。
- **断层**：`relay/channel/openai/relay_realtime.go:22-31` 的 `OpenaiRealtimeHandler` 先分流到 `managedRealtimeHandler`（`relay/channel/openai/managed_realtime.go:210`）或 `mainRealtimeHandler`（`relay/channel/openai/main_realtime.go:46`）。`BeginStreamAttempt` 对 Realtime 必设这两类所有权之一，因此合并在 `relay_realtime.go:60-78, 106-118, 246-255` 的 `requestplugin.NewRealtime` 不会执行。
- **现行处理器特征**：`managedRealtimeHandler` 与 `mainRealtimeHandler` 共用 `startRealtimeRelayReaders`（`managed_realtime.go:158`），两路读协程仅把帧送入单一 `loop:` 协程串行读写 `ClientWs`/`TargetWs`。
  - `mainRealtimeHandler` 在 `response.done` 调用 `service.PreWssConsumeQuota`（`service/quota.go:105`），同包已有返回本轮实际扣费的 `service.PreWssConsumeQuotaAmount`。
  - `managedRealtimeHandler` 在 `response.done` 调用 `a.finishRound(c, info, local)`（`managed_realtime.go:64-145`），汇总到累计 `a.usage` 并通过 `service.ReserveRealtimeStreamUsage(info, a.usage)`（`service/stream_realtime_reservation.go:11-25`）向同一 `BillingSession` 补充累计预留（`BillingSession.Reserve`，`service/billing_session.go:169-210`）。当前 `finishRound` 与 `ReserveRealtimeStreamUsage` 仅返回 `error`，未返回本轮选定用量及本次累计费用差额。
  - `service/stream_lifecycle.go:235-237` 在 `outcome.Failed` 时会调用 `info.StreamSession.CloseUpstream()`；对严格 Realtime 若轮次因 `reply_stopped` 失败，不关闭底层 `TargetWs` 才能维持多轮连接继续后续轮次。
  - `relay/requestplugin/socket.go:619-632` 的 `Realtime.stop` 仅发送错误事件与 `response.cancel`，未向 `StreamSession` 标记 `reply_stopped`；`StreamSession.CommitDelivery` 对错误事件仅设 `ErrorDelivered = true`。

### 2.3 HTTP `requestplugin.Reply` 与严格流式生命周期（已核实）
- **当前顺序**：`controller/relay.go:243-296` 在重试循环中复用 `relayInfo`；每次尝试调用 `service.BeginStreamAttempt(c, relayInfo)`（`service/stream_lifecycle.go:26`）后调用 `finishReply := requestplugin.Reply(c, relayFormat, relayInfo)`（`relay/requestplugin/reply.go:76`），再进入各协议处理器，而处理器内部在返回前即调用 `service.PostTextConsumeQuota` -> `service.FinalizeStreamUsage`（`service/stream_lifecycle.go:127`）。
- **跨重试与顺序冲突**：
  1. `BeginStreamAttempt` 当前未清理上一轮遗留的 `FinishReply`（若本轮无匹配插件，`requestplugin.Reply` 直接返回空函数而不覆盖字段）。
  2. `FinalizeStreamUsage` 早于 `finishReply()` 运行 `StreamWriter.Finish()` 并冻结 `StreamResult`，使 `replyWriter` 末尾持有的文本（`held`）或 `endStream()` 阶段触发的 `stopStream()` 无法进入交付计量与结算。
  3. `relayWriter.Write` 在流式模式下将帧入队即返回 `len(data), nil`（`reply.go:834-847`）；`replyWriter.out`（`reply.go:1138-1144`）丢弃底层 `Write` 错误；`replyWriter.stopped` 为真时 `Write` 也返回 `len(data), nil`。
  4. `strictClaudeStream`（`relay/channel/claude/strict_stream.go:451`）禁用 `StreamSession` 并按上游原文推进 `EffectiveContent` 和 `estimatedOutput`（第 793-798 行），导致启用了脱敏/拦截插件时即使提前结束，仍按原文计数且将 `stopStream()` 取消误判为 `client_gone`。

### 2.4 `providerplugin.openWebSocket`（已核实）
- `relay/channel/providerplugin/chain.go:74-78` 的 `runChain` 在返回前调用 `ObserveTransport` 与 `ObserveHTTP`；同一文件第 281-302 行的 `openWebSocket` 直接返回 `converter.respond(c, http.Header{})`，未接入 `ObserveTransport` 与 `ObserveHTTP`。

---

## 3. 设计与数据流

### 3.1 渠道敏感字段与流式校验合并（`controller/channel.go`、`model/claude_stream_policy.go`）
- **局部 JSON 保留**：重构 `preserveSensitiveChannelSettingsForUpdate`，当 `*channel.Setting != ""` 且 `originSetting.AccountBalanceToken != ""` 时：
  1. 将 `*channel.Setting` 解析为 `map[string]json.RawMessage`。
  2. 若存在 `"account_balance_token"` 且解析为字符串并 `strings.TrimSpace` 后等于 `maskedChannelSensitiveToken`（`***`），仅把该键替换为 `common.Marshal(originSetting.AccountBalanceToken)` 的结果，再重新序列化写回 `*channel.Setting`。
  3. 不再通过 `dto.ChannelSettings` + `SetSetting` 往返重写整份 JSON，完整保留 `"stream_protocol_validation": null`、`"claude_stream_validation": null` 及未知扩展字段。
- **旧字段 `null` 清理与校验**：在 `PreserveStreamValidationSetting` 中，未提供 `stream_protocol_validation` 但提供 `claude_stream_validation` 时，若 `old.StreamProtocolValidation != nil` 返回 `ErrLegacyStreamValidationConflict`；再用 `common.Unmarshal(raw, &value)` 校验 `*bool` 类型；若 `value == nil`，删除 `"claude_stream_validation"` 并标记 `legacyCleared = true`，防止后续回填循环把旧 `old.ClaudeStreamValidation` 重新写回。

### 3.2 Realtime 接入 `requestplugin.NewRealtime`（`service/`、`relay/requestplugin/socket.go`、`relay/channel/openai/`）

#### 3.2.1 累计费用与本轮用量接口
- 在 `service/stream_realtime_reservation.go` 抽出纯计算函数 `CalculateRealtimeStreamQuota(info *relaycommon.RelayInfo, usage *dto.RealtimeUsage) int`（按既有 `calculateAudioQuota`、`noteQuotaClamp`、`TryTieredSettle` 及 `usage.TotalTokens == 0 -> 0` 规则计算累计目标额度）；`ReserveRealtimeStreamUsage` 复用该函数后调用 `reserver.Reserve(quota)`。严格模式始终只通过 `ReserveRealtimeStreamUsage` 补充累计预留，**绝不调用 `PreWssConsumeQuotaAmount`**。
- 在 `relay/channel/openai/managed_realtime.go` 的 `realtimeStreamAccounting` 新增 `lastQuota int`，并将 `finishRound` 签名改为：
  ```go
  func (a *realtimeStreamAccounting) finishRound(c *gin.Context, info *relaycommon.RelayInfo, local *dto.RealtimeUsage) (*dto.RealtimeUsage, int, error)
  ```
  执行顺序固定为：计算本轮选定 `selected`（并累加到 `a.usage`）→ 计算累计 `targetQuota := service.CalculateRealtimeStreamQuota(info, a.usage)` → 调用 `service.ReserveRealtimeStreamUsage(info, a.usage)` → 成功后计算本轮费用差额 `roundQuota := max(0, targetQuota-a.lastQuota)` 并更新 `a.lastQuota = targetQuota`，同时返回由本轮 `selected` 构造的 `*dto.RealtimeUsage` 与 `roundQuota`。

#### 3.2.2 唯一 `response.done` 处理顺序与 `reply_stopped` 标记
- 在 `relay/requestplugin/socket.go` 的 `Realtime` 持有 `info *relaycommon.RelayInfo`（而非缓存首轮 `StreamSession` 指针），使多轮重置 `info.StreamSession` 后仍指向当前轮次会话。
- `Realtime` 提供唯一收尾方法 `ServerDone(message []byte, settle func(stopped bool) (*dto.RealtimeUsage, int))`（既有 `ServerEvent` 在 `eventType == "response.done"` 时直接委托 `r.ServerDone(message, func(bool) (*dto.RealtimeUsage, int) { return usage, quota })`，保持原有调用与单测不变）。
- `ServerDone` 严格按三步执行：
  1. **释放或拦停本轮回复**：若找到 `response` 且 `w := response.writer` 非空且处于 `w.mode != replyPassing`：
     - 若此前未停止：调用 `w.message(message)`；若 `!w.stopped` 再调用 `w.endStream()`。
     - 若本轮（含 `endStream()` 阶段）触发停止：确保调用 `r.stop(response, false)`，并通过 `response.out(r, w.released(message))` 发送脱敏/截止后的 `response.done`，`r.stopping--`。
     - 否则（正常通过）：`response.out` 已在 `endStream()` 放出队列并写出 `response.done`；若 `w == nil || w.mode == replyPassing` 则直接 `response.out(r, message)`。
  2. **严格选量并补充预留**：调用 `settledUsage, roundQuota := settle(w != nil && w.stopped)`（在 `managedRealtimeHandler` 中先确认若 `stopped || ReplyStopError() != nil` 则调用 `FailRelay(StreamEndReasonReplyStopped, ...)`，再调用 `a.finishRound`，并立即置 `active = false` 与 `roundStarted = false` 防止退出循环后重复调用）。
  3. **使用本轮实际选定用量和费用上报**：删除 `r.responses[response.id]`、追加插件步骤记录，并调用 `r.report(response, settledUsage, roundQuota)`。
- **插件拦停记账与保活连接**：
  - 在 `Realtime.stop(response, cancel)` **发送 `realtimeError` 之前**，若 `r.info != nil && r.info.StreamSession != nil`，先调用 `r.info.StreamSession.MarkReplyStopped(stopErr, false)` 记录本轮拦停（不在中途直接调用 `FailRelay`，以免同轮后续 `response.done` 被 `StreamSession.ObserveEvent` 的终止守卫截断并误退出整个连接）；随后发送错误事件（`CommitDelivery` 会把 `ErrorDelivered` 置为 `true`）；若在回答中途停止（`cancel == true`），向 `toTarget` 发送当前 `response.id` 的 `response.cancel`。
  - 在 `managedRealtimeHandler` 的 `ServerDone` 回调或意外中断收尾进入 `finishRound` 前，将 `ReplyStopError()` 提升为 `FailRelay(relaycommon.StreamEndReasonReplyStopped, stopErr)`。
  - 在 `service/stream_lifecycle.go` 修改：
    ```go
    if info.RelayFormat != types.RelayFormatOpenAIRealtime || (outcome.Failed && reason != relaycommon.StreamEndReasonReplyStopped) {
        info.StreamSession.CloseUpstream()
    }
    ```
    确保严格 Realtime 轮次因 `reply_stopped` 结束时不关闭 `TargetWs`，连接可继续处理后续轮次。

#### 3.2.3 写失败优先保存与每个插件调用点即时退出
- `mainRealtimeHandler` 与 `managedRealtimeHandler` 各自在 `loop:` 协程内维护“首个写错误优先”状态（`writeFailed bool`、`recordWriteError(actor string, err error)` 仅在 `!writeFailed` 时记录首个错误及来源，后续回调写失败不再覆盖首个原因）：
  - `toClient`：若 `writeFailed` 直接返回；否则写 `info.ClientWs`（`managedRealtimeHandler` 带 15s write deadline）并检查错误；失败立即调用 `recordWriteError("downstream", err)`（`managedRealtimeHandler` 同时调 `info.StreamSession.ClientFailed(err)`、`clientGone = true`、`active = true`），成功后写入 `info.StreamDiagnostic.WriteDownstreamPayload(msg)`（`managedRealtimeHandler` 并在 `!recoverable && !duplicate` 时立即推进 `CommitDelivery` 与 `outputEstimator`）。
  - `toTarget`：若 `writeFailed` 直接返回；否则写 `info.TargetWs` 并检查错误；失败立即调用 `recordWriteError("upstream", err)`（`managedRealtimeHandler` 调 `info.StreamSession.EndRead(err)`、`active = true`）。
- 每个插件调用点必须立即检查并退出：
  1. `plugins.ClientEvent(event.Type, frame.data)` 之后：**先判断 `if writeFailed { break loop }`**，再判断 `if dropped { continue }`；被 `dropped` 且 `writeFailed == false` 时跳过写入上游与输入 token 统计。
  2. `plugins.ServerEvent(...)`（非 `response.done`）之后：立即检查 `if writeFailed { break loop }`（覆盖释放帧写失败、`realtimeError` 写失败及 `response.cancel` 写失败），不再进入音频计量或 `terminalError` 分支。
  3. `plugins.ServerDone(...)`（`response.done`）之后：在重置轮次状态之前先检查 `if writeFailed || reserveErr != nil { break loop }`；由于 `settle` 内已执行 `a.finishRound` 并将 `active = false`，退出循环后不会二次结算，也不开启下一轮。
  4. `managedRealtimeHandler` 的 `response.audio.delta` 计数：在 `plugins != nil` 时，若 `toClient` 未写出（即响应已停止被丢弃），不向 `local.OutputTokenDetails.AudioTokens` 累加音频 token（保留接收侧 `RecordReceivedMedia`）。

### 3.3 HTTP `requestplugin.Reply` 与 `StreamWriter` / `strictClaudeStream` 协同

#### 3.3.1 跨重试清理与回调注册（`relay/common/relay_info.go`、`service/stream_lifecycle.go`、`relay/requestplugin/reply.go`）
- `RelayInfo` 增加 `FinishReply func()` 与 `OnReplyDelivered func([]byte)`（均标记 `json:"-"`）。
- `service.BeginStreamAttempt` 开头（`FreezeStreamValidation` 前）无条件重置 `info.FinishReply = nil` 与 `info.OnReplyDelivered = nil`。
- `requestplugin.Reply` 仅在实际安装 `replyWriter` 时创建 `sync.Once` 包装的 `finishOnce`（调用 `writer.finish()`），赋值 `info.FinishReply = finishOnce` 并返回 `finishOnce`；无匹配实例时不触碰 `info.FinishReply`。`controller/relay.go:296` 的 `finishReply()` 保持兜底调用。

#### 3.3.2 通用严格流与 `replyWriter` 写/刷错误透传（`relay/requestplugin/reply.go`、`relay/common/stream_session.go`、`service/stream_lifecycle.go`）
- `replyWriter` 增加 `writeErr error` 与 `deliveredFrames [][]byte`，并在写/刷出错时通过 `info.StreamSession.MarkReplyWriteError(err)` 记录（与 `MarkReplyStopped` 一样不受 `s.disabled` 屏蔽，供 `strictClaudeStream` 观测）：
  - `replyWriter.out` / `replyPassing` 写 `w.ResponseWriter.Write(data)` 时检查短写和返回错误，保存首个 `w.writeErr`（不再 `_ = Write`）；若启用 `w.info.OnReplyDelivered` 且写出无错，将本次 `data` 暂存到 `w.deliveredFrames`。
  - `replyWriter` 实现 `FlushError() error`（并让 `Flush()` 调用 `_ = w.FlushError()`）：逐层 `Unwrap` `w.ResponseWriter` 调用 `http.NewResponseController(target).Flush()`，失败则保存 `w.writeErr`、`MarkReplyWriteError` 并清空 `w.deliveredFrames`，成功则按顺序把 `w.deliveredFrames` 交给 `w.info.OnReplyDelivered` 并清空。
  - `replyWriter.endStream()` 在 `w.socket == nil` 时补充调用 `flushLocked()`（走同一 `FlushError` 提交逻辑）。
- `replyWriter.stopStream()`：先对 `w.info.StreamSession` 调用 `FailRelay(relaycommon.StreamEndReasonReplyStopped, ...)`，再写出错误帧并经 `flushResponseWriter` 记录 `w.writeErr == nil`，调用 `w.info.StreamSession.MarkReplyStopped(stopErr, w.writeErr == nil)`，更新 `StreamStatus` 并 `w.cancel()`。
- `service.FinalizeStreamUsage` 开头（`info.StreamSession.ObserveContext()`、`info.StreamWriter.Finish()` 与 `info.StreamSession.Snapshot()` 之前），若 `info.StreamSession.Active()` 且 `info.FinishReply != nil`，先调用 `info.FinishReply()`，确保尾部 `held` 文本刷新入 `StreamWriter` 或 `stopStream()` 先于快照和计费执行。

#### 3.3.3 原生严格 Claude 实际交付计量与 `errClaudeReplyStopped` 哨兵语义（`relay/channel/claude/strict_stream.go`）
- **哨兵错误与统一检查**：
  - 定义包内哨兵错误 `var errClaudeReplyStopped = errors.New("stream stopped by reply plugin")`。
  - `writeClaudeFrame(c, session, raw, terminal)` 在 `!terminal && session != nil` 时：写出前以及 `Write` / `Flush` 返回后，若 `session.ReplyStopError() != nil` 一律直接返回 `errClaudeReplyStopped`（优先于 `cancel()` 触发的 `context.Canceled`，不再返回 `nil`，也不误归类为 `client_gone`）。
  - 在循环首部及 3 处 `writeClaudeFrame` 调用点（`ping`、空数据事件、常规事件）：
    - `errors.Is(err, errClaudeReplyStopped)` 或 `info.StreamSession.ReplyStopError() != nil` 时，统一设置：
      `reason = relaycommon.StreamEndReasonReplyStopped`、`endErr = err`、`errorDelivered = info.StreamSession.ReplyErrorDelivered()`，立即 `break loop`，**跳过后续的 `countClaudeStreamBillableTools`、`EffectiveContent` 与 `estimatedOutput` 累加**。
  - 循环退出后、构建 `result` 与 `usage` 之前：若 `reason != relaycommon.StreamEndReasonClientGone && info.FinishReply != nil`，调用 `info.FinishReply()`；随后检查 `ReplyStopError()`（捕获 `endStream()` 阶段触发的拦停）与 `ReplyWriteError()`（捕获末尾刷新写失败），分别归类为 `reply_stopped` 或 `client_gone`。
  - 终端错误写出守卫增加 `reason != relaycommon.StreamEndReasonReplyStopped && !errorDelivered`，确保不补发第二条 `event: error`。
- **实际放行且成功写出的 Claude 交付计量**：
  - 在 `strictClaudeStream` 中，若安装有回复插件（`info.FinishReply != nil`），初始化请求局部的 `deliveredTracker := relaycommon.NewStreamSession(types.RelayFormatClaude)` 与 `deliveredScanner := relaycommon.StreamFrameScanner{}`，绑定 `info.OnReplyDelivered` 并在退出循环与收尾清理后解除；每次 `FlushError()` 成功后通过该回调接收实际写出并刷新的 SSE 字节：
    1. 使用 `deliveredScanner` 切出完整 SSE 帧，经 `relaycommon.StreamFramePayload(frame)` 提取事件名与 `data`；
    2. 对非空且非 `[DONE]` 且非错误事件（`!relaycommon.IsStreamErrorEvent(eventName, payload)`）的帧，调用 `deliveredTracker.CommitDelivery(payload)`；
    3. 从 `deliveredTracker.TakeDeliveredText()` 取出实际放行/脱敏后的文本，若非空白（或 `deliveredTracker.Snapshot().Effective` 为真，覆盖工具调用），设置 `result.EffectiveContent = true`，并喂给 `outputEstimator.Add(info.UpstreamModelName, text)` 累计 `estimatedOutput`；
    4. 主循环内原 `writeClaudeFrame` 后的上游原文 `EffectiveContent` / `estimatedOutput` 累计仅在 `info.FinishReply == nil` 时执行。

### 3.4 `providerplugin.openWebSocket` 接入流式门控（`relay/channel/providerplugin/chain.go`）
- 在 `openWebSocket`（`chain.go:301`）接收 `resp, err := converter.respond(c, http.Header{})` 后、返回前，若 `err == nil && resp != nil`：
  ```go
  info.StreamSession.ObserveTransport(resp, nil)
  info.StreamSession.ObserveHTTP(resp)
  ```
- 与 `runChain` 保持完全一致：仅 `resp.StatusCode == http.StatusOK` 会打开 `StreamResponseGate`；非 200 的 `upstreamErrorResponse` 或 `prime` 失败仍保持门控关闭。

---

## 4. API、数据模型与配置

- 无 HTTP 接口、请求/响应字段、权限 scope、数据库表、列、索引、迁移或全局配置变更。
- 仅修改请求尝试内部结构：`RelayInfo.FinishReply`、`RelayInfo.OnReplyDelivered`、`StreamSession` 的回复状态（`MarkReplyStopped` / `ReplyStopError` / `ReplyErrorDelivered` / `MarkReplyWriteError` / `ReplyWriteError`）以及 `realtimeStreamAccounting.lastQuota`。

---

## 5. 边界情况与错误处理

- **渠道合并**：`account_balance_token: "***"` 搭配 `stream_protocol_validation: null / true / false / 省略`、`claude_stream_validation: null / false` 与未知扩展字段；`claude_stream_validation` 非 bool 值报错，为 `null` 时清理该键；`account_balance_token: ""` 仍清空 token。
- **Realtime**：
  - 严格模式多轮累计预留不重复扣款（验证每轮精准 `roundQuota` 差额与 `BillingSession.preConsumedQuota`）；
  - 兼容模式保留逐轮 `PreWssConsumeQuotaAmount`；
  - 插件拦停轮次标记 `reply_stopped` 且不关闭整条 Realtime 连接，后续轮次可继续；
  - `ClientEvent` 拒信、`ServerEvent`（含 `response.cancel`）及 `ServerDone` 中 `toClient`/`toTarget` 写失败均优先保留首个错误并立即退出循环，不二次结算也不覆盖首个错误。
- **HTTP `Reply` + 严格流式**：
  - 跨渠道重试时前一次 `FinishReply` 在 `BeginStreamAttempt` 清零，不串调旧 writer；
  - 通用严格流与严格 Claude 均覆盖流中途拦停、末尾 `endStream` 拦停、脱敏/持有文本后的实际交付计量、以及末尾刷新失败不误标成功或 `ErrorDelivered`。
- **`providerplugin.openWebSocket`**：覆盖 200 SSE 打开门控并走严格校验，以及 `prime` 失败/非 200 保持门控关闭。

---

## 6. Main Chain Impact

- **同步执行**：渠道编辑仅走管理接口 `UpdateChannel`；`openWebSocket` 与 `BeginStreamAttempt` 仅做 O(1) 指针赋值/状态初始化；`FinishReply` 只是把同协程内的 `replyWriter.finish()` 前移到结算前（`sync.Once` 保证最多执行一次）；`onDelivered` 仅在启用回复插件且走 `strictClaudeStream` 时于 flush 成功后解析已放出帧，未启用插件时完全零开销；Realtime 插件逻辑仅在配置了对应实例时在既有单写者 `loop:` 协程运行。
- **异步执行**：既有异步消费日志队列与请求插件 `report` 后台队列不变，无新增 goroutine、定时任务或持久化写入。

## 7. Shared Resource Audit

| 资源 | 主链现有使用 | 本方案改动 |
| --- | --- | --- |
| `channels` 表与缓存 | 渠道分配读取 | 仅修复管理端 `UpdateChannel` 内存 JSON 合并，无新 SQL/索引/锁 |
| `StreamSession` / `StreamResponseGate` / `RelayInfo` | 单次尝试请求私有 | 新增请求局部字段与 `ObserveTransport`/`ObserveHTTP` 调用，短锁不跨 I/O |
| `BillingSession` | 单次尝试/WS 会话预留与结算 | 仅抽取只读费用计算供差额计算，仍只通过既有 `Reserve` 预留 |
| `ClientWs` / `TargetWs` | Realtime 单协程读写 | 仍在同一 `loop:` 协程写，无新并发写或连接池变动 |
| `request_plugins` 配置快照与报告队列 | 已有插件计划与异步上报 | 复用已有快照与报告队列，无新 Redis key、表或全局 map |

## 8. Concurrency Analysis

- 30k / 100k RPM 下：未启用请求插件时新增 DB/Redis 调用、锁、goroutine 均为 0；启用请求插件时不新增 goroutine 或跨请求共享锁，严格 Realtime 仅增加常量级 `lastQuota` 差值计算，严格 Claude 仅复用局部 `StreamSession` 短锁处理已放行帧。此结论来自调用链分析，非压测实测。

---

## 9. 验证计划

1. **渠道合并回归**（`controller` + `model`）：覆盖 `UpdateChannel` 提交 `account_balance_token: "***"` 与 `stream_protocol_validation: null / true / false`、清理 `claude_stream_validation: null`、保留未知字段及拒绝冲突/非法类型。
2. **Realtime 多轮与写失败回归**（`relay/channel/openai` + `relay/requestplugin`）：
   - 严格模式与兼容模式分别断言**每轮精确用量与费用**（含免费/零用量轮次、多轮累计预留差额不重复扣款）；
   - 验证严格模式中插件中途/末尾拦停记为 `reply_stopped` 且连接不断开，后续轮次可继续正常响应和计费；
   - 验证 `ClientEvent`、`ServerEvent`（含 `response.cancel`）及 `ServerDone` 的 `toClient`/`toTarget` 写失败均立即退出且首个错误不被覆盖、不二次结算。
3. **跨重试与 HTTP `Reply` + 严格流式回归**（`service` + `relay/requestplugin` + `relay/channel/claude`）：
   - 跨渠道重试：第一轮有回复插件、第二轮无插件时，`BeginStreamAttempt` 清空 `FinishReply`，不调用旧尝试 writer；
   - 通用严格流（`StreamWriter` + `FinalizeStreamUsage`）：验证脱敏与末尾 `held` 文本刷新后交付结算，以及 `endStream` 拦停记 `reply_stopped`；
   - 原生严格 Claude（`strictClaudeStream`）：验证脱敏后（如 `***`）与被持有/拦停内容按**实际放行且成功写出刷新**的值计入 `EffectiveContent` 和 `estimatedOutput`（不再按上游原文），中途与末尾拦停均记 `reply_stopped` 且不补发第二条错误帧。
4. **`providerplugin.openWebSocket` 回归**（`relay/channel/providerplugin`）：验证 200 响应打开 `StreamResponseGate` 并走严格校验，非 200 或首包前失败保持门控关闭。
5. 运行受影响包的 `go test`、`-race` 与 `go vet`，实施完毕后再按实际代码回写更新本设计文档。
