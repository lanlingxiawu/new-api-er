package common

import (
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/stretchr/testify/assert"
)

func TestIsOpenAIResponseOnlyModel(t *testing.T) {
	assert.True(t, IsOpenAIResponseOnlyModel("o3-pro"))
	assert.True(t, IsOpenAIResponseOnlyModel("my-o3-deep-research-x"))
	assert.True(t, IsOpenAIResponseOnlyModel("o4-mini-deep-research"))
	assert.False(t, IsOpenAIResponseOnlyModel("gpt-4o"))
	assert.False(t, IsOpenAIResponseOnlyModel(""))
}

func TestIsImageGenerationModel(t *testing.T) {
	assert.True(t, IsImageGenerationModel("dall-e-3"))
	assert.True(t, IsImageGenerationModel("DALL-E-2")) // lowercased internally
	assert.True(t, IsImageGenerationModel("gpt-image-1"))
	assert.True(t, IsImageGenerationModel("flux-pro"))
	// prefix: matcher
	assert.True(t, IsImageGenerationModel("imagen-3.0"))
	assert.False(t, IsImageGenerationModel("x-imagen-3.0")) // prefix must be at start
	assert.False(t, IsImageGenerationModel("gpt-4o"))
}

func TestWanEndpointsDistinguishImagesFromVideos(t *testing.T) {
	for _, name := range []string{
		"wan2.7-image-pro", "wan2.7-image", "wan2.6-image", "wan2.6-t2i",
		"wan2.5-t2i-preview", "wan2.2-t2i-flash", "wan2.2-t2i-plus",
		"wanx2.1-t2i-turbo", "wanx2.1-t2i-plus", "wanx2.0-t2i-turbo",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Contains(t, GetEndpointTypesByChannelType(constant.ChannelTypeAli, name), constant.EndpointTypeImageGeneration)
		})
	}
	for _, name := range []string{
		"wanx2.1-t2v-plus", "wanx2.1-t2v-turbo", "wanx2.1-i2v-plus", "wanx2.1-i2v-turbo",
	} {
		t.Run(name, func(t *testing.T) {
			assert.NotContains(t, GetEndpointTypesByChannelType(constant.ChannelTypeAli, name), constant.EndpointTypeImageGeneration)
		})
	}
}

// /v1/models reports the DeepSeek Search and Fetch routing names with their
// own endpoint on the channels that relay them; chat models keep their list.
func TestDeepSeekToolRoutingNamesReportTheirEndpoint(t *testing.T) {
	for _, channelType := range []int{constant.ChannelTypeDeepSeek, constant.ChannelTypeNewAPI} {
		assert.Equal(t, []constant.EndpointType{constant.EndpointTypeDeepSeekToolsSearch}, GetEndpointTypesByChannelType(channelType, constant.DeepSeekSearchModel))
		assert.Equal(t, []constant.EndpointType{constant.EndpointTypeDeepSeekToolsFetch}, GetEndpointTypesByChannelType(channelType, constant.DeepSeekFetchModel))
	}
	assert.Equal(t, []constant.EndpointType{constant.EndpointTypeOpenAI, constant.EndpointTypeOpenAIResponse, constant.EndpointTypeAnthropic}, GetEndpointTypesByChannelType(constant.ChannelTypeDeepSeek, "deepseek-flash"))
}
