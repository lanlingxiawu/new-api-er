package aws

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stagedAwsBody struct {
	mu     sync.Mutex
	prefix *bytes.Reader
	tail   *bytes.Reader
	gate   <-chan int
	cancel context.CancelFunc
	delay  time.Duration
	closed chan struct{}
	once   sync.Once
}

func (b *stagedAwsBody) Read(p []byte) (int, error) {
	if b.prefix.Len() > 0 {
		return b.prefix.Read(p)
	}
	b.mu.Lock()
	cancel := b.cancel
	b.cancel = nil
	gate := b.gate
	delay := b.delay
	b.mu.Unlock()
	if cancel != nil {
		if gate != nil {
			select {
			case <-gate:
			case <-b.closed:
				return 0, io.ErrClosedPipe
			}
		}
		cancel()
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-b.closed:
				timer.Stop()
				return 0, io.ErrClosedPipe
			}
		}
	}
	if b.tail.Len() > 0 {
		return b.tail.Read(p)
	}
	return 0, io.EOF
}

func (b *stagedAwsBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestAwsBedrockPostDisconnectDrainCapturesFinalUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name        string
		enabled     bool
		wantSource  string
		wantOutput  int
		wantDrained bool
	}{
		{
			name:        "enabled_captures_late_message_delta_usage",
			enabled:     true,
			wantSource:  "upstream",
			wantOutput:  321,
			wantDrained: true,
		},
		{
			name:        "disabled_cancels_immediately_without_drain",
			enabled:     false,
			wantSource:  "mixed",
			wantOutput:  0,
			wantDrained: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := operation_setting.GetStreamUsageSetting()
			operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: tc.enabled})
			t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

			var prefixBuf, tailBuf bytes.Buffer
			require.NoError(t, writeAwsStreamEvent(&prefixBuf, `{"type":"message_start","message":{"id":"msg_aws_drain","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":1400,"cache_read_input_tokens":900,"output_tokens":1}}}`))
			require.NoError(t, writeAwsStreamEvent(&prefixBuf, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
			require.NoError(t, writeAwsStreamEvent(&prefixBuf, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello bedrock"}}`))
			require.NoError(t, writeAwsStreamEvent(&prefixBuf, `{"type":"content_block_stop","index":0}`))
			require.NoError(t, writeAwsStreamEvent(&tailBuf, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":321}}`))
			require.NoError(t, writeAwsStreamEvent(&tailBuf, `{"type":"message_stop"}`))

			writer := newAwsNotifyingResponseWriter("content_block_stop")
			c, _ := gin.CreateTestContext(writer)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)

			info := &relaycommon.RelayInfo{
				IsStream:        true,
				DisablePing:     true,
				RelayFormat:     relaytypes.RelayFormatClaude,
				OriginModelName: awsTestModel,
				ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAws, UpstreamModelName: awsTestModel},
			}
			info.SetEstimatePromptTokens(600)
			service.BeginStreamAttempt(c, info)

			body := &stagedAwsBody{
				prefix: bytes.NewReader(prefixBuf.Bytes()),
				tail:   bytes.NewReader(tailBuf.Bytes()),
				gate:   writer.notified,
				cancel: cancel,
				delay:  20 * time.Millisecond,
				closed: make(chan struct{}),
			}
			t.Cleanup(func() { _ = body.Close() })

			client := newAwsTestClient(relaycommon.StreamDiagnosticHTTPClient{
				Capture: info.StreamDiagnostic,
				Stream:  info.StreamSession,
				Client: awsHTTPClientFunc(func(req *http.Request) (*http.Response, error) {
					return newAwsStreamResponse(req, body), nil
				}),
			})
			adaptor := &Adaptor{
				AwsClient: client,
				AwsReq:    newAwsStreamInput(),
			}

			apiErr, rawUsage := awsStreamHandler(c, info, adaptor)
			require.Nil(t, apiErr)
			settled := service.FinalizeStreamUsage(c, info, rawUsage)

			assert.True(t, info.StreamResult.ClientGone)
			assert.Equal(t, tc.wantSource, info.StreamResult.UsageSource)
			require.NotNil(t, info.StreamResult.Diagnostic.DeliveryEvidence)
			assert.Equal(t, tc.wantDrained, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrained)
			if tc.enabled {
				assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrainCapturedUsage)
				assert.Equal(t, 1400, settled.PromptTokens)
				assert.Equal(t, tc.wantOutput, settled.CompletionTokens)
				assert.Equal(t, 900, settled.PromptTokensDetails.CachedTokens)
				assert.NotContains(t, writer.Body.String(), "message_delta", "must not write drained frames to disconnected client")
			} else {
				// 开关关闭不读尾帧。message_start 的输入和缓存仍按既有断线规则确认，未覆盖的输出用已交付内容估算。
				assert.False(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrainCapturedUsage)
				assert.Equal(t, 1400, settled.PromptTokens)
				assert.Equal(t, 900, settled.PromptTokensDetails.CachedTokens)
				assert.Equal(t, 1, info.StreamResult.Diagnostic.UsageEvidence["output_tokens"])
				assert.Equal(t, service.EstimateTokenByModel(info.UpstreamModelName, "hello bedrock"), settled.CompletionTokens)
				assert.NotContains(t, writer.Body.String(), "message_delta")
			}
		})
	}
}
