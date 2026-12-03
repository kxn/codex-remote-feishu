package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/app/nodehub"
)

const maxNodeProxyBodyBytes = 8 << 20

var ErrPortNotAllowed = errors.New("ERR_PORT_NOT_ALLOWED")

// PortAllowlist restricts edge port preview tunneling strictly to explicitly authorized loopback ports.
type PortAllowlist struct {
	mu    sync.Mutex
	ports map[int]time.Time
}

func NewPortAllowlist() *PortAllowlist {
	return &PortAllowlist{ports: map[int]time.Time{}}
}

func (a *PortAllowlist) Allow(port int, ttl time.Duration) {
	if a == nil || port <= 0 || port > 65535 {
		return
	}
	exp := time.Time{}
	if ttl > 0 {
		exp = time.Now().UTC().Add(ttl)
	}
	a.mu.Lock()
	if a.ports == nil {
		a.ports = map[int]time.Time{}
	}
	a.ports[port] = exp
	a.mu.Unlock()
}

func (a *PortAllowlist) Revoke(port int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	delete(a.ports, port)
	a.mu.Unlock()
}

func (a *PortAllowlist) IsAllowed(port int) bool {
	if a == nil || port <= 0 || port > 65535 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.ports[port]
	if !ok {
		return false
	}
	if !exp.IsZero() && time.Now().UTC().After(exp) {
		delete(a.ports, port)
		return false
	}
	return true
}

// HandleHTTPProxy forwards a proxied HTTP request strictly to `127.0.0.1:<port>`
// when `<port>` is present in the node's explicit PortAllowlist (never dialing arbitrary LAN/external hosts).
func HandleHTTPProxy(ctx context.Context, allowlist *PortAllowlist, req nodehub.HTTPProxyRequest) (*nodehub.HTTPProxyResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if allowlist == nil || !allowlist.IsAllowed(req.Port) {
		return nil, fmt.Errorf("%w: port %d is not allowlisted for edge preview", ErrPortNotAllowed, req.Port)
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	targetPath := strings.TrimSpace(req.Path)
	if targetPath == "" {
		targetPath = "/"
	}
	if !strings.HasPrefix(targetPath, "/") {
		targetPath = "/" + targetPath
	}
	targetPath = path.Clean(targetPath)
	if strings.HasSuffix(req.Path, "/") && targetPath != "/" {
		targetPath += "/"
	}

	targetURL := fmt.Sprintf("http://127.0.0.1:%d%s", req.Port, targetPath)
	if strings.TrimSpace(req.Query) != "" {
		targetURL += "?" + req.Query
	}

	var bodyReader io.Reader
	if req.BodyBase64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(req.BodyBase64)
		if err != nil {
			return nil, fmt.Errorf("decode proxy request body: %w", err)
		}
		bodyReader = bytes.NewReader(decoded)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, err
	}
	for k, vals := range req.Headers {
		switch strings.ToLower(k) {
		case "host", "connection", "upgrade", "proxy-authorization", "authorization":
			continue
		default:
			for _, v := range vals {
				httpReq.Header.Add(k, v)
			}
		}
	}

	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxNodeProxyBodyBytes))
	if err != nil {
		return nil, err
	}
	respHeaders := map[string][]string{}
	for k, vals := range resp.Header {
		switch strings.ToLower(k) {
		case "connection", "transfer-encoding":
			continue
		default:
			respHeaders[k] = append([]string(nil), vals...)
		}
	}
	return &nodehub.HTTPProxyResponse{
		StatusCode: resp.StatusCode,
		Headers:    respHeaders,
		BodyBase64: base64.StdEncoding.EncodeToString(respBytes),
	}, nil
}
