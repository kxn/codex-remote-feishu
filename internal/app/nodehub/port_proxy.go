package nodehub

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
)

const maxHubProxyBodyBytes = 8 << 20

// ProxyNodeHTTP forwards an HTTP request over `/ws/node` to a node's whitelisted loopback port.
func (s *Server) ProxyNodeHTTP(ctx context.Context, nodeID string, port int, subPath string, w http.ResponseWriter, r *http.Request) {
	if s == nil || s.registry == nil {
		writeNodeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "node_hub_unavailable", "message": "NodeHub unavailable"})
		return
	}
	if !s.registry.IsOnline(nodeID) {
		writeNodeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "node_offline", "message": "Edge node is offline"})
		return
	}
	if port <= 0 || port > 65535 {
		writeNodeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_port", "message": "Port must be between 1 and 65535"})
		return
	}

	var bodyB64 string
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxHubProxyBodyBytes))
		if err != nil {
			writeNodeJSON(w, http.StatusBadRequest, map[string]any{"error": "read_body_failed", "message": err.Error()})
			return
		}
		if len(raw) > 0 {
			bodyB64 = base64.StdEncoding.EncodeToString(raw)
		}
	}

	headers := map[string][]string{}
	for k, vals := range r.Header {
		switch strings.ToLower(k) {
		case "host", "connection", "upgrade", "proxy-authorization", "authorization", "cookie":
			continue
		default:
			headers[k] = append([]string(nil), vals...)
		}
	}

	targetPath := subPath
	if !strings.HasPrefix(targetPath, "/") {
		targetPath = "/" + targetPath
	}

	var resp HTTPProxyResponse
	err := s.registry.Call(ctx, nodeID, MethodHTTPProxy, HTTPProxyRequest{
		Port:       port,
		Method:     r.Method,
		Path:       targetPath,
		Query:      r.URL.RawQuery,
		Headers:    headers,
		BodyBase64: bodyB64,
	}, &resp)
	if err != nil {
		status := http.StatusBadGateway
		code := "proxy_failed"
		if strings.Contains(err.Error(), "ERR_PORT_NOT_ALLOWED") {
			status = http.StatusForbidden
			code = "port_not_allowed"
		}
		writeNodeJSON(w, status, map[string]any{"error": code, "message": err.Error()})
		return
	}

	for k, vals := range resp.Headers {
		switch strings.ToLower(k) {
		case "connection", "transfer-encoding", "content-length":
			continue
		default:
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
	}
	status := resp.StatusCode
	if status <= 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if resp.BodyBase64 != "" {
		if rawOut, decErr := base64.StdEncoding.DecodeString(resp.BodyBase64); decErr == nil {
			_, _ = w.Write(rawOut)
		}
	}
}
