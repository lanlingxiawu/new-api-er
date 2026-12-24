package types

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestToGeminiError_RPCStatusAndMaskedMessage(t *testing.T) {
	e := NewErrorWithStatusCode(
		errors.New("upstream rejected input at https://provider.example/v1beta"),
		ErrorCodeBadResponseStatusCode,
		http.StatusBadRequest,
	)
	got := e.ToGeminiError("https://provider.example")
	require.Equal(t, http.StatusBadRequest, got.Code)
	require.Equal(t, "INVALID_ARGUMENT", got.Status)
	require.NotContains(t, got.Message, "provider.example")
	require.Contains(t, got.Message, "upstream rejected input")

	timeout := NewErrorWithStatusCode(errors.New("deadline"), ErrorCodeRelayTimeout, http.StatusGatewayTimeout)
	timed := timeout.ToGeminiError()
	require.Equal(t, http.StatusGatewayTimeout, timed.Code)
	require.Equal(t, "DEADLINE_EXCEEDED", timed.Status)

	unavailable := NewErrorWithStatusCode(errors.New("bad gateway"), ErrorCodeBadResponse, http.StatusBadGateway)
	down := unavailable.ToGeminiError()
	require.Equal(t, http.StatusBadGateway, down.Code)
	require.Equal(t, "UNAVAILABLE", down.Status)
}
