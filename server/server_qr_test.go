package server

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServer_QR_DefaultLink(t *testing.T) {
	s := newTestServer(t, newTestConfig(t, ""))
	response := request(t, s, "GET", "/v1/qr?topic=mytopic", "", nil)
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "image/png", response.Header().Get("Content-Type"))
	require.Equal(t, "public, max-age=3600", response.Header().Get("Cache-Control"))
	// PNG signature, then verify the encoded payload via the URL builder
	require.Equal(t, []byte{0x89, 'P', 'N', 'G'}, response.Body.Bytes()[:4])
	target, err := s.qrTargetURL("mytopic", "")
	require.Nil(t, err)
	require.Equal(t, "http://127.0.0.1:12345/mytopic", target)
}

func TestServer_QR_AppLink(t *testing.T) {
	s := newTestServer(t, newTestConfig(t, ""))
	response := request(t, s, "GET", "/v1/qr?topic=mytopic&link=app", "", nil)
	require.Equal(t, http.StatusOK, response.Code)
	target, err := s.qrTargetURL("mytopic", "app")
	require.Nil(t, err)
	require.Equal(t, "ntfy://127.0.0.1:12345/mytopic", target)
}

func TestServer_QR_InvalidTopic(t *testing.T) {
	s := newTestServer(t, newTestConfig(t, ""))
	response := request(t, s, "GET", "/v1/qr?topic=not%20valid%20", "", nil)
	require.Equal(t, http.StatusBadRequest, response.Code)
	response = request(t, s, "GET", "/v1/qr", "", nil)
	require.Equal(t, http.StatusBadRequest, response.Code)
}

func TestServer_QR_GetOnly(t *testing.T) {
	s := newTestServer(t, newTestConfig(t, ""))
	// POST falls through to the generic topic routes (same as other /v1/* POSTs); it must never serve a QR image
	response := request(t, s, "POST", "/v1/qr?topic=mytopic", "", nil)
	require.NotEqual(t, "image/png", response.Header().Get("Content-Type"))
}
