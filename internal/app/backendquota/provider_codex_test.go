package backendquota

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

func runFakeCodexSession(t *testing.T, checkNativeProvider bool, handler func(method string, id string) map[string]any) (*codexSessionResult, error) {
	t.Helper()
	clientReader, serverWriter := io.Pipe()
	serverReader, clientWriter := io.Pipe()

	errCh := make(chan error, 1)
	go func() {
		defer serverWriter.Close()
		scanner := bufio.NewScanner(serverReader)
		for scanner.Scan() {
			var req map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
				continue
			}
			method, _ := req["method"].(string)
			id, _ := req["id"].(string)
			if id == "" {
				continue // notification such as initialized
			}
			resp := handler(method, id)
			if resp == nil {
				continue
			}
			raw, err := json.Marshal(resp)
			if err != nil {
				errCh <- err
				return
			}
			if _, err := serverWriter.Write(append(raw, '\n')); err != nil {
				errCh <- err
				return
			}
		}
		errCh <- scanner.Err()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	snap, err := runCodexQuotaSession(ctx, clientReader, clientWriter, "1.0.0", checkNativeProvider, time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC))
	_ = clientWriter.Close()
	_ = clientReader.Close()
	<-errCh
	return &codexSessionResult{snap: snap}, err
}

type codexSessionResult struct {
	snap interface{ HasDisplayableQuota() bool }
}

func TestRunCodexQuotaSessionOfficialPlusAndNonOfficialSuppression(t *testing.T) {
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

	t.Run("official chatgpt plus account", func(t *testing.T) {
		clientReader, serverWriter := io.Pipe()
		serverReader, clientWriter := io.Pipe()

		go func() {
			defer serverWriter.Close()
			scanner := bufio.NewScanner(serverReader)
			for scanner.Scan() {
				var req map[string]any
				if json.Unmarshal(scanner.Bytes(), &req) != nil {
					continue
				}
				id, _ := req["id"].(string)
				method, _ := req["method"].(string)
				if id == "" {
					continue
				}
				var payload map[string]any
				switch method {
				case "initialize":
					payload = map[string]any{"id": id, "result": map[string]any{"userAgent": "codex/0.169.1"}}
				case "config/read":
					payload = map[string]any{"id": id, "result": map[string]any{"config": map[string]any{"chatgpt_base_url": "https://chatgpt.com/backend-api/"}}}
				case "account/read":
					payload = map[string]any{"id": id, "result": map[string]any{"account": map[string]any{"type": "chatgpt", "planType": "plus"}}}
				case "account/rateLimits/read":
					payload = map[string]any{
						"id": id,
						"result": map[string]any{
							"rateLimits": map[string]any{
								"limitId":  "codex",
								"planType": "plus",
								"primary":  map[string]any{"usedPercent": 31, "windowDurationMins": 300, "resetsAt": now.Add(3 * time.Hour).Unix()},
							},
						},
					}
				}
				raw, _ := json.Marshal(payload)
				_, _ = serverWriter.Write(append(raw, '\n'))
			}
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		snap, err := runCodexQuotaSession(ctx, clientReader, clientWriter, "1.0.0", true, now)
		_ = clientWriter.Close()
		_ = clientReader.Close()
		if err != nil {
			t.Fatalf("runCodexQuotaSession failed: %v", err)
		}
		if snap == nil || snap.PlanType != "plus" || *snap.Groups[0].Windows[0].RemainingPercent != 69 {
			t.Fatalf("unexpected codex quota snapshot: %#v", snap)
		}
	})

	t.Run("native custom model provider suppressed", func(t *testing.T) {
		res, err := runFakeCodexSession(t, true, func(method, id string) map[string]any {
			switch method {
			case "initialize":
				return map[string]any{"id": id, "result": map[string]any{}}
			case "config/read":
				return map[string]any{"id": id, "result": map[string]any{"config": map[string]any{"model_provider": "openrouter", "chatgpt_base_url": "https://chatgpt.com/backend-api/"}}}
			default:
				t.Fatalf("unexpected RPC after custom provider rejection: %s", method)
				return nil
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.snap.HasDisplayableQuota() {
			t.Fatalf("expected nil quota for custom model_provider, got %#v", res.snap)
		}
	})

	t.Run("non-official chatgpt_base_url suppressed", func(t *testing.T) {
		res, err := runFakeCodexSession(t, false, func(method, id string) map[string]any {
			switch method {
			case "initialize":
				return map[string]any{"id": id, "result": map[string]any{}}
			case "config/read":
				return map[string]any{"id": id, "result": map[string]any{"config": map[string]any{"chatgpt_base_url": "https://proxy.example.com/backend-api/"}}}
			default:
				t.Fatalf("unexpected RPC after non-official base URL rejection: %s", method)
				return nil
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.snap.HasDisplayableQuota() {
			t.Fatalf("expected nil quota for non-official base URL")
		}
	})

	t.Run("apiKey account suppressed", func(t *testing.T) {
		sawAccountRead := false
		res, err := runFakeCodexSession(t, true, func(method, id string) map[string]any {
			switch method {
			case "initialize":
				return map[string]any{"id": id, "result": map[string]any{}}
			case "config/read":
				return map[string]any{"id": id, "result": map[string]any{"config": map[string]any{}}}
			case "account/read":
				sawAccountRead = true
				return map[string]any{"id": id, "result": map[string]any{"account": map[string]any{"type": "apiKey"}}}
			default:
				t.Fatalf("unexpected RPC after apiKey account rejection: %s", method)
				return nil
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !sawAccountRead {
			t.Fatal("expected account/read to be reached when config/read returns {}")
		}
		if res.snap.HasDisplayableQuota() {
			t.Fatalf("expected nil quota for apiKey account")
		}
	})

	t.Run("method not found -32601 returns nil without error", func(t *testing.T) {
		sawAccountRead := false
		sawRateLimitsRead := false
		res, err := runFakeCodexSession(t, true, func(method, id string) map[string]any {
			switch method {
			case "initialize":
				return map[string]any{"id": id, "result": map[string]any{}}
			case "config/read":
				return map[string]any{"id": id, "result": map[string]any{"config": map[string]any{}}}
			case "account/read":
				sawAccountRead = true
				return map[string]any{"id": id, "result": map[string]any{"account": map[string]any{"type": "chatgpt", "planType": "plus"}}}
			case "account/rateLimits/read":
				sawRateLimitsRead = true
				return map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "Method not found"}}
			default:
				return nil
			}
		})
		if err != nil {
			t.Fatalf("expected nil error for -32601, got %v", err)
		}
		if !sawAccountRead || !sawRateLimitsRead {
			t.Fatalf("expected account/read and account/rateLimits/read to be reached, got account=%t rateLimits=%t", sawAccountRead, sawRateLimitsRead)
		}
		if res.snap.HasDisplayableQuota() {
			t.Fatalf("expected nil quota on -32601")
		}
	})
}
