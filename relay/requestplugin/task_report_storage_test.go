package requestplugin

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/require"
)

// Every operation other than Size would dereference the nil embedded storage.
type oversizedReportBody struct{ common.BodyStorage }

func (oversizedReportBody) Size() int64 { return maxTaskRequestBytes + 1 }

func TestTaskReportOmitsOversizedBodyWithoutReading(t *testing.T) {
	server, received := newService(t)
	setupPlugins(t, "[]")
	registerNetPlugin(t)
	setInstances(t, `[{"id":"sink","name":"Sink","plugin":"rp-net","enabled":true,"global":true,"config":{"url":"`+server.URL+`/report","target":"`+server.URL+`/ingress"}}]`)
	c, _ := reportContext(t, `{"model":"video"}`, time.Now())
	_, _, _, apiErr := SubmitIngress(c, types.RelayFormatTask, "video")
	require.Nil(t, apiErr)
	receive(t, received)
	common.CleanupBodyStorage(c)
	c.Set(common.KeyBodyStorage, oversizedReportBody{})
	stored := TaskReport(c, newInfo())
	require.NotNil(t, stored)
	require.Equal(t, []string{"sink"}, stored.Instances)
	require.Empty(t, stored.Request)
}
