package helper

import (
	"net/http/httptest"
	"testing"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestStreamDeadlineOwnershipAfterNativeHandoff(t *testing.T) {
	prevUsage := operation_setting.GetStreamUsageSetting()
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prevUsage) })
	for _, usageEnabled := range []bool{false, true} {
		operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: usageEnabled})
		for _, active := range []bool{true, false} {
			name := "disabled_native_handoff"
			if active {
				name = "active_managed_stream"
			}
			if usageEnabled {
				name = "usage_on_" + name
			} else {
				name = "usage_off_" + name
			}
			t.Run(name, func(t *testing.T) {
				recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest("POST", "/", nil)
				session := relaycommon.NewStreamSession(types.RelayFormatOpenAI)
				c.Writer = relaycommon.NewStreamWriter(c.Writer, session, nil)
				if !active {
					session.Disable() // native Claude owns parsing after this handoff
				}
				ExtendWriteDeadline(c)
				if active {
					require.Empty(t, recorder.deadlines, "managed budget must not be reset externally")
				} else {
					require.Len(t, recorder.deadlines, 1, "passive wrappers must not swallow deadline renewal")
				}
				recorder.deadlines = nil
				SetEventStreamHeaders(c)
				_, err := c.Writer.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
				require.NoError(t, err)
				require.Len(t, recorder.deadlines, 1, "exactly one writer must own the byte budget")
				require.True(t, recorder.deadlines[0].After(time.Now()))
			})
		}
	}
}

func TestSetEventStreamHeadersKeepsPendingManagedWriterOutermost(t *testing.T) {
	prev := operation_setting.GetStreamUsageSetting()
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

	recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	session := relaycommon.NewStreamSession(types.RelayFormatOpenAI)
	session.ResponseGate = &relaycommon.StreamResponseGate{}
	session.SetValidationEnabled(true)
	c.Writer = relaycommon.NewDownstreamCaptureWriter(c.Writer, nil)
	c.Writer = relaycommon.NewStreamWriter(c.Writer, session, nil)

	SetEventStreamHeaders(c)

	managed, ok := c.Writer.(*relaycommon.StreamWriter)
	require.True(t, ok, "managed writer must stay outermost while response gate is pending")
	capture, ok := managed.ResponseWriter.(*relaycommon.DownstreamCaptureWriter)
	require.True(t, ok, "capture must remain directly under the managed writer for retry unwrapping")
	_, ok = capture.ResponseWriter.(*streamResponseWriter)
	require.True(t, ok, "deadline wrapper must sit under the capture wrapper")
	_, err := c.Writer.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
	require.NoError(t, err)
	require.Len(t, recorder.deadlines, 1)
	require.Contains(t, recorder.Body.String(), `"content":"ok"`)
}
