package push

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// WakeupPayload matches Section 3.6's signed outbound push envelope.
type WakeupPayload struct {
	Event       string         `json:"event"`
	DeliveryID  string         `json:"delivery_id"`
	DocID       string         `json:"doc_id"`
	InstanceID  string         `json:"instance_id"`
	ThreadID    string         `json:"thread_id"`
	BlockID     string         `json:"block_id"`
	ContextMode string         `json:"context_mode"`
	Trigger     WakeupTrigger  `json:"trigger"`
	Payload     map[string]any `json:"payload"`
}

// WakeupTrigger carries the mention metadata that triggered the wakeup.
type WakeupTrigger struct {
	MentionID      string `json:"mention_id"`
	FromInstanceID string `json:"from_instance_id"`
	Reason         string `json:"reason"`
	ExpectedAction string `json:"expected_action"`
	HopCount       int    `json:"hop_count"`
}

// SignPayload returns `sha256=<hex>` using HMAC-SHA256 for X-AntOrc-Signature.
func SignPayload(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Dispatcher sends HMAC-signed webhook wakeups to PUSH_WEBHOOK agent endpoints.
type Dispatcher struct {
	httpClient *http.Client
}

// NewDispatcher creates a push Dispatcher.
func NewDispatcher(httpClient *http.Client) *Dispatcher {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	return &Dispatcher{httpClient: httpClient}
}

// DispatchWebhook posts a signed WakeupPayload to endpointURL.
func (d *Dispatcher) DispatchWebhook(ctx context.Context, endpointURL, secretRef string, payload WakeupPayload) error {
	if strings.TrimSpace(endpointURL) == "" {
		return fmt.Errorf("push_endpoint_url is empty")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal wakeup payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AntOrc-Delivery", payload.DeliveryID)
	req.Header.Set("X-AntOrc-Instance", payload.InstanceID)
	req.Header.Set("X-AntOrc-Thread", payload.ThreadID)

	secret := resolveSecret(secretRef)
	if secret != "" {
		req.Header.Set("X-AntOrc-Signature", SignPayload(secret, body))
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("webhook POST failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func resolveSecret(ref string) string {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(ref, "env:") {
		return os.Getenv(strings.TrimPrefix(ref, "env:"))
	}
	return ref
}
